package restore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image/producer"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/runtime/usage"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/jobrequest"
	"github.com/condatainer/condatainer/internal/scheduler/jobscript"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
)

// Submitted is one rebuild handed to the scheduler. The artifact is not
// available yet; a later restore adopts what the job publishes.
type Submitted struct {
	Artifact string
	Name     string
	Identity meta.KeyRef
	JobID    string
	Log      string // where the job logs, empty for one that was already queued
	// Destination is the project path the job will write, empty for a
	// store-addressed artifact.
	Destination string
	// DependsOn are the job IDs this one waits for, sorted by step order.
	DependsOn []string
	// Queued reports that the job was already in flight and this restore
	// submitted nothing. Re-running a restore is how it is resumed.
	Queued bool
}

// jobs is one restore's scheduler partition: which steps the scheduler runs,
// which are produced inside somebody else's job, and the IDs to wait on.
type jobs struct {
	sched model.Client
	// submit and deferred are keyed by stepKey, and record decisions made
	// before any step ran.
	submit   map[string]bool
	deferred map[string]bool
	// specs are the parsed directives per artifact, for the steps that have any.
	specs map[string]*model.ScriptSpecs
	// ids map a submitted artifact to its job ID, filled as submissions land.
	ids map[string]string
	// graph and prepared are the steps whose jobs are not submitted yet. A node is named by stepKey.
	graph    model.Graph
	prepared map[string]preparedStep
	// nodes map an artifact of the graph to its last node.
	nodes map[string]string
	// answers are what the job of one step reads on its standard input, keyed by stepKey.
	answers map[string][]string
	// inputs are the --input lines the job of one step reads before its answers, keyed by stepKey.
	inputs map[string][]string
}

// stepKey identifies one step. A destination step is one output rather than one
// artifact, so two paths selecting one artifact are two jobs.
func stepKey(step Step) string { return step.Artifact + "\x00" + step.Destination }

// artifactKey is the stepKey of the step that has no destination. A build
// dependency always is one.
func artifactKey(artifact string) string { return artifact + "\x00" }

// preparedStep is a step that has reserved where its job will publish.
type preparedStep struct {
	step        Step
	reservation *reservation
	log         *string // where the job logs, once its script is written
}

// inJob reports whether a job of this restore, submitted or prepared, makes the artifact.
func (j *jobs) inJob(artifact string) bool { return j.ids[artifact] != "" || j.nodes[artifact] != "" }

// waitFor is the job IDs a step must run after: those of the dependencies this
// restore submitted, plus any it found already queued from an earlier one. A
// dependency already installed, or produced inside this step's own job, is
// nothing to wait on. Neither is one that shares the step's job ID, as the jobs
// of one HTCondor DAG do.
func (j *jobs) waitFor(step Step) []string {
	var ids []string
	for _, dependency := range step.needs() {
		if id, ok := j.ids[dependency]; ok && id != "" && id != j.ids[step.Artifact] {
			ids = append(ids, id)
		}
	}
	return ids
}

// planJobs decides which of a plan's rebuilds the scheduler will run, before any of them starts.
//   - It reads each rebuild's directives out of its vendored recipe and hands the decision to partition.
//   - An empty result means everything runs here: submission was not asked for, no scheduler is installed, or this is already the job.
func planJobs(ctx context.Context, root string, verified *lock.Verified, plan *Plan, opts Options) *jobs {
	j := &jobs{
		submit:   map[string]bool{},
		deferred: map[string]bool{},
		specs:    map[string]*model.ScriptSpecs{},
		ids:      map[string]string{},
		prepared: map[string]preparedStep{},
		nodes:    map[string]string{},
	}
	log := logging.FromContext(ctx)
	sched := submitter(opts)
	if sched == nil {
		if !opts.SubmitJobs && !config.IsInsideContainer() && anyCallsForJob(verified, plan) {
			scheduler.WarnUnusable()
		}
		return j
	}
	j.sched = sched

	// What each step declares for itself, and whether that alone calls for a job.
	needs := map[string]bool{}
	transient := map[string]bool{}
	steps := slices.DeleteFunc(slices.Clone(plan.Steps), Step.Skipped)
	for _, step := range steps {
		if step.Action != ActionBuild {
			continue
		}
		transient[stepKey(step)] = isTransient(step, opts)
		entry, ok := verified.Entries[step.Artifact]
		if !ok {
			continue
		}
		specs, err := recipeSpecs(entry)
		if err != nil {
			// A recipe that will not parse is the rebuild's problem to report,
			// not the partition's. Running it here surfaces the real error.
			log.Debug("cannot read scheduler directives", "name", step.Name, "err", err)
			continue
		}
		j.specs[step.Artifact] = specs
		needs[stepKey(step)] = callsForJob(entry.Manifest.Type, specs)
	}

	// A job holds it already, so it is reported and waited on whatever its recipe says now.
	for key := range opts.queued {
		needs[key] = true
	}

	j.submit, j.deferred = partition(steps, needs, transient)
	j.answers = jobAnswers(steps, transient, opts.Answers)
	j.inputs = jobLines(steps, transient, func(s Step) []string { return build.OverrideLines(inputsOf(s, opts.Inputs)) })
	return j
}

// MarkJobs records on plan which rebuilds a scheduler job would run, and which are already waited on. It submits and reserves nothing.
func MarkJobs(ctx context.Context, root string, plan *Plan, opts Options) {
	queue := planJobs(ctx, root, plan.verified, plan, opts)
	for i, step := range plan.Steps {
		if step.Action != ActionBuild || step.Skipped() {
			continue
		}
		key := stepKey(step)
		plan.Steps[i].InJob = queue.submit[key] || queue.deferred[key]
		plan.Steps[i].Queued = opts.queued[key]
	}
}

// jobAnswers is, per step, the answers its job reads: its own and those of the build dependencies it produces itself.
//   - A job asks in the order of its plan, so they are listed in the order of this one.
func jobAnswers(steps []Step, transient map[string]bool, answers map[string][]string) map[string][]string {
	return jobLines(steps, transient, func(s Step) []string { return answers[s.Artifact] })
}

// inputsOf are the --input sources that step's artifact declares.
func inputsOf(step Step, overrides []build.InputOverride) []build.InputOverride {
	var out []build.InputOverride
	for _, o := range overrides {
		if slices.Contains(step.Inputs, o.Name) {
			out = append(out, o)
		}
	}
	return out
}

// jobLines is, per step, the lines its job reads: lines of its own rebuild and of the build dependencies it produces itself.
func jobLines(steps []Step, transient map[string]bool, lines func(Step) []string) map[string][]string {
	out := map[string][]string{}
	for _, step := range steps {
		if step.Action != ActionBuild {
			continue
		}
		inside := map[string]bool{step.Artifact: true}
		// Dependencies precede dependents, so one reverse pass reaches a whole inline chain.
		for i := len(steps) - 1; i >= 0; i-- {
			if !inside[steps[i].Artifact] {
				continue
			}
			for _, dependency := range steps[i].DependsOn {
				if transient[artifactKey(dependency)] {
					inside[dependency] = true
				}
			}
		}
		var got []string
		for _, other := range steps {
			if other.Action == ActionBuild && (stepKey(other) == stepKey(step) || transient[stepKey(other)] && inside[other.Artifact]) {
				got = append(got, lines(other)...)
			}
		}
		if len(got) > 0 {
			out[stepKey(step)] = got
		}
	}
	return out
}

// callsForJob reports whether a rebuild of this type is a scheduler job by itself:
// its recipe carries directives, or its kind is one build.always_submit names.
func callsForJob(typ artifact.Type, specs *model.ScriptSpecs) bool {
	return model.HasSchedulerSpecs(specs) ||
		build.AlwaysSubmit(typ)
}

// anyCallsForJob reports whether a rebuild of the plan calls for a job.
func anyCallsForJob(verified *lock.Verified, plan *Plan) bool {
	return slices.ContainsFunc(plan.Steps, func(step Step) bool {
		entry, ok := verified.Entries[step.Artifact]
		if !ok || step.Action != ActionBuild || step.Skipped() {
			return false
		}
		specs, err := recipeSpecs(entry)
		return err == nil && callsForJob(entry.Manifest.Type, specs)
	})
}

// partition splits a plan into the steps the scheduler runs (submit) and the build
// dependencies a submitted job produces itself (deferred). needs says which steps
// call for a job of their own (callsForJob).
//
// The split is decided before the first step runs: a dependency comes before its
// dependent, and where it runs depends on the dependent's fate. Three rules:
//
//   - A build dependency is never its own job. It is produced inside its dependent's job, since its restore-scoped directory cannot cross a job boundary. --keep-build-deps makes it an ordinary step with its own job.
//   - A step needs the scheduler when its recipe, or a build dependency it produces inline, carries directives. Otherwise a heavy dependency would drag its light dependent onto the login node.
//   - A step whose dependency, or the root it runs over, was submitted is submitted too, waiting on it: its input does not exist yet.
//
// It takes no scheduler, checkout or filesystem, which is why it is separate.
func partition(steps []Step, needs, transient map[string]bool) (submit, deferred map[string]bool) {
	submit, deferred = map[string]bool{}, map[string]bool{}

	// A build dependency's directives are its dependent's, since its dependent's
	// job is where it runs. Dependencies precede dependents in the order, so one
	// forward pass carries a whole inline chain up — which is why this does not
	// skip transient steps: a dependency two levels down reaches the top only by
	// being carried through the one between.
	for _, step := range steps {
		key := stepKey(step)
		for _, dependency := range step.DependsOn {
			if depKey := artifactKey(dependency); transient[depKey] && needs[depKey] {
				needs[key] = true
			}
		}
	}

	here, queued := map[string]bool{}, map[string]bool{} // artifact -> provided without a job, or by one
	for _, step := range steps {
		key := stepKey(step)
		if step.Action != ActionBuild {
			here[step.Artifact] = here[step.Artifact] || step.Action != ActionCopy
			continue
		}
		if transient[key] {
			continue
		}
		submit[key] = needs[key]
		for _, dependency := range step.needs() {
			if queued[dependency] && !here[dependency] {
				submit[key] = true
			}
		}
		if submit[key] {
			queued[step.Artifact] = true
		} else {
			here[step.Artifact] = true
		}
	}

	// A build dependency is skipped here only when every dependent that would open
	// it runs in a job. One local dependent still needs it now, and the job
	// rebuilds its own copy.
	dependents := map[string][]string{}
	for _, step := range steps {
		if step.Action != ActionBuild {
			continue
		}
		for _, dependency := range step.DependsOn {
			dependents[dependency] = append(dependents[dependency], stepKey(step))
		}
	}
	for i := len(steps) - 1; i >= 0; i-- {
		step := steps[i]
		key := stepKey(step)
		if !transient[key] {
			continue
		}
		above := dependents[step.Artifact]
		if len(above) == 0 {
			continue
		}
		elsewhere := true
		for _, dependent := range above {
			if !submit[dependent] && !deferred[dependent] {
				elsewhere = false
				break
			}
		}
		deferred[key] = elsewhere
	}
	return submit, deferred
}

// recipeSpecs reads the resources a rebuild would run under: the recipe's resource headers, and its scheduler directives.
//   - The vendored recipe is read as a locked build reads it, so the two agree on its resource headers.
//   - It is parsed from the bytes the entry was verified with, so no file is read and messages name the overlay.
//   - Nothing else about the build is set up, so this stays cheap enough to run over every step before the first one starts.
//   - A Conda build has no recipe and never carries directives.
func recipeSpecs(entry *lock.Entry) (*model.ScriptSpecs, error) {
	text, ok := entry.Sources[meta.RecipeFileName]
	if !ok {
		return nil, nil
	}
	rec, err := recipe.Parse(meta.RecipeParseName(entry.Manifest.BuildType), bytes.NewReader(text))
	if bad, ok := notation.Embedded(err, "vendored recipe"); ok {
		return nil, fmt.Errorf("cannot parse the vendored recipe for %s:\n%s", entry.Manifest.Name, bad.Lines())
	}
	if err != nil {
		return nil, fmt.Errorf("cannot parse the vendored recipe for %s: %w", entry.Manifest.Name, err)
	}
	return scheduler.ReadScriptSpecsText(entry.Manifest.Name, text, rec.Resources.Request(), jobrequest.Subjects{})
}

// prepare reserves where one rebuild will land and adds its job to the graph.
//   - The reservation is an ordinary producer lock carrying the job ID, so the job adopts it on install and no second mechanism tells "queued" from "being built".
//   - A lock held by a live job means an earlier restore submitted this artifact: it is reported and nothing is resubmitted, which is the whole of resume.
//   - It returns nothing for a step that went into the graph.
func (j *jobs) prepare(root string, entry *lock.Entry, step Step, opts Options) (*Submitted, *Result, *Failure) {

	fail := func(format string, args ...any) *Failure {
		return &Failure{Artifact: step.Artifact, Name: step.Name, Reason: fmt.Sprintf(format, args...)}
	}
	queued := func(info producer.Info) *Submitted {
		// Recorded like a fresh submission: a dependent of this step still has to
		// wait for the job that is already running it.
		j.ids[step.Artifact] = info.JobID
		delete(j.nodes, step.Artifact)
		return &Submitted{Artifact: step.Artifact, Name: step.Name, Identity: step.Identity,
			Destination: step.Destination, JobID: info.JobID, Queued: true}
	}

	reservation, adopted, err := reserve(root, entry, step, opts)
	if err != nil {
		var producing *producer.ProducingError
		if errors.As(err, &producing) {
			return queued(producing.Info), nil, nil
		}
		return nil, nil, fail("cannot reserve where the job will publish: %v", err)
	}
	if adopted != nil {
		// It appeared between planning and now. Nothing to submit, and the
		// result is honest about where it came from.
		return nil, adopted, nil
	}

	var log string
	node := model.Node{Name: stepKey(step), Script: func() (path string, err error) {
		path, log, err = j.writeScript(root, entry, step, jobOptions(root, reservation.path, opts))
		return path, err
	}}
	for _, dependency := range step.needs() {
		if parent := j.nodes[dependency]; parent != "" {
			node.After = append(node.After, parent)
		} else if id := j.ids[dependency]; id != "" {
			node.AfterJobs = append(node.AfterJobs, id)
		}
	}
	j.graph.Jobs = append(j.graph.Jobs, node)
	j.prepared[node.Name] = preparedStep{step, reservation, &log}
	j.nodes[step.Artifact] = node.Name
	return nil, nil, nil
}

// submitGraph submits the prepared steps and empties the graph.
//   - done is called for each, with its job or why there is none. A step after one that was refused is not submitted, and its error is model.ErrParentNotSubmitted.
//   - A refused step gives its reservation back, and the ones that do not wait for it are still submitted.
func (j *jobs) submitGraph(ctx context.Context, done func(step Step, submitted *Submitted, err error)) {
	graph := j.graph
	j.graph, j.nodes = model.Graph{}, map[string]string{}
	_ = model.SubmitGraph(ctx, j.sched, graph, func(node model.Node, id model.JobID, err error) error {
		p := j.prepared[node.Name]
		delete(j.prepared, node.Name)
		if err != nil {
			p.reservation.release()
			done(p.step, nil, err)
			return nil
		}
		done(p.step, j.handOver(ctx, p, id.String()), nil)
		return nil
	})
}

// release gives back the reservations of the steps that were prepared and not submitted.
func (j *jobs) release() {
	for _, p := range j.prepared {
		p.reservation.release()
	}
}

// handOver records the job of a step and gives it the reservation.
func (j *jobs) handOver(ctx context.Context, p preparedStep, jobID string) *Submitted {
	step := p.step
	logging.FromContext(ctx).Info("Submitted scheduler job", "kind", "note",
		"type", j.sched.Kind().Type, "jobID", jobID, "name", step.Name)
	info := producer.Info{
		Runner:    string(j.sched.Kind().Type),
		JobID:     jobID,
		Node:      producer.Hostname(),
		PID:       os.Getpid(),
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	if err := p.reservation.detach(info); err != nil {
		// The job is already queued, so the reservation cannot be given back.
		// It will run and publish; the lock it could not claim only means a
		// concurrent producer is not warned off.
		logging.FromContext(ctx).Warn("Could not hand the reservation to the job",
			"name", step.Name, "jobID", jobID, "err", err)
	}
	j.ids[step.Artifact] = jobID
	return &Submitted{Artifact: step.Artifact, Name: step.Name, Identity: step.Identity,
		Destination: step.Destination, JobID: jobID, Log: *p.log, DependsOn: j.waitFor(step)}
}

// jobOptions are the options the job that is to publish at path repeats.
//   - One reserved in the project publishes there, though the name may be free again by the time it runs.
func jobOptions(root, path string, opts Options) Options {
	if opts.Layer == "" && filepath.Dir(filepath.Dir(path)) == lock.ImagesPath(root) {
		opts.Layer = config.LayerProject
	}
	return opts
}

// writeScript writes the batch job that re-enters restore for one artifact, and returns the path to submit and the one the job logs to.
//   - The job runs `project restore --only`, so the node recomputes the plan and produces that artifact with its build dependencies.
//   - Nothing about the build is serialized: the lock is the specification.
func (j *jobs) writeScript(root string, entry *lock.Entry, step Step, opts Options) (script, log string, err error) {

	// Copied because two project destinations selecting one artifact are two
	// jobs off one parse, and each fills in its own control settings.
	specs := &model.ScriptSpecs{}
	if parsed := j.specs[step.Artifact]; parsed != nil {
		copied := *parsed
		specs = &copied
	}
	if model.IsUnparsed(specs) {
		return "", "", fmt.Errorf("the recipe has scheduler directives that cannot be read: %w", specs.SpecErr)
	}
	// The same chain a catalog build resolves: the build defaults, then the
	// recipe's own directives.
	specs.Spec = build.EffectiveResourceSpec(specs)
	// Parsed from a scratch copy of the vendored recipe, which is gone. The job
	// header echoes it, and a path that no longer exists is worse than none.
	specs.ScriptPath = ""
	workdir, err := project.WorkDir(root, specs.Control.WorkDir)
	if err != nil {
		return "", "", err
	}
	specs.Control.WorkDir = workdir
	build.SetJobName(specs, entry.Manifest.Name)
	if scheduler.ProxyPerJob(scheduler.ProxyCreate) {
		specs.ProxyVia = jobscript.LoginNode()
	}
	build.SetJobTarget(specs)
	if err := build.ApplyShellSettings(j.sched.Kind(), specs); err != nil {
		return "", "", err
	}

	// A destination is part of the name, so the logs of two of them can be told apart.
	jobName := entry.Manifest.Name
	if step.Destination != "" {
		jobName += "-" + strings.TrimSuffix(filepath.Base(step.Destination), ".sqf")
	}
	jobSpec := &model.JobSpec{
		Name:           jobName,
		Command:        restoreCommand(root, step, opts) + build.JobInput(j.inputs[stepKey(step)], j.answers[stepKey(step)]),
		Specs:          specs,
		OverrideOutput: true,
		Metadata: []model.HeaderRow{
			{Name: "Target", Value: entry.Manifest.Name},
			{Name: "Identity", Value: step.Identity.Digest()},
			{Name: "Project", Value: root},
		},
	}
	scriptPath, err := scheduler.WriteNewJobScript(j.sched.Kind(), jobSpec, build.LogsDir())
	if err != nil {
		return "", "", fmt.Errorf("cannot create the batch script: %w", err)
	}
	return scriptPath, specs.Control.AbsStdout(), nil
}

// restoreCommand is what the job runs: the same restore, narrowed to one
// artifact and carrying the policy flags that decided this plan; the lock carries the match mode.
//
// --project is passed rather than relied on: a project is anchored on the
// working directory, and the job's is set from the root, but naming it keeps
// the job correct under a scheduler that resolves the directory differently.
func restoreCommand(root string, step Step, opts Options) string {
	var cmd strings.Builder
	cmd.WriteString(utils.SelfCommand())
	cmd.WriteString(" project restore --project ")
	cmd.WriteString(utils.ShellQuote(root))
	cmd.WriteString(" --only ")
	cmd.WriteString(utils.ShellQuote(step.Artifact))
	if opts.SkipPrebuilt {
		cmd.WriteString(" --no-prebuilt")
	}
	if opts.KeepBuildDeps {
		cmd.WriteString(" --keep-build-deps")
	}
	if opts.Replace {
		cmd.WriteString(" --replace")
	}
	if opts.Layer != "" {
		cmd.WriteString(" --layer ")
		cmd.WriteString(utils.ShellQuote(string(opts.Layer)))
	}
	if opts.Wait {
		cmd.WriteString(" --wait")
	}
	for _, flag := range usage.JobFlags(usage.KindCreate, opts.Usage) {
		cmd.WriteString(" ")
		cmd.WriteString(flag)
	}
	return cmd.String()
}

// reservation is the claim a submitting process leaves on where a job will
// publish, whether that is the store or a project path.
type reservation struct {
	tx    *store.Transaction
	guard *producer.Guard
	path  string
}

func (r *reservation) release() {
	if r.tx != nil {
		r.tx.Abort()
	}
	if r.guard != nil {
		r.guard.Release() //nolint:errcheck
	}
}

func (r *reservation) detach(info producer.Info) error {
	if r.tx != nil {
		return r.tx.Detach(info)
	}
	r.guard.Handoff() // the job owns the lock now; releasing it here would free the target
	r.guard = nil
	return producer.Overwrite(producer.Path(r.path), info)
}

// reserve claims the pathname a submitted job will write, so a second restore
// reports the queued job instead of submitting a duplicate.
//
// It returns an adopted result when an exact copy turned up between planning and
// submission, which is a race worth winning rather than an error.
func reserve(root string, entry *lock.Entry, step Step, opts Options) (*reservation, *Result, error) {
	if step.Destination != "" {
		target := filepath.Join(root, filepath.FromSlash(step.Destination))
		if err := utils.MkdirAllShared(filepath.Dir(target)); err != nil {
			return nil, nil, err
		}
		guard, err := producer.AcquireLocal(target)
		if err != nil {
			return nil, nil, err
		}
		return &reservation{guard: guard, path: target}, nil, nil
	}
	tx, err := store.Begin(entry.Manifest.Name, entry.Identity, opts.storeOptions(root, step, entry.Equiv))
	if err != nil {
		return nil, nil, err
	}
	if !tx.Reserved() {
		candidate, err := tx.Commit()
		if err != nil {
			return nil, nil, err
		}
		return nil, &Result{
			Artifact: step.Artifact, Name: step.Name, Identity: step.Identity,
			Found: step.Found, Verdict: step.verdict(), Outcome: OutcomeAdopted,
			Path: candidate.Path, Layout: candidate.Layout,
		}, nil
	}
	return &reservation{tx: tx, path: tx.TargetPath}, nil, nil
}
