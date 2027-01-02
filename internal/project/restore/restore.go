package restore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/condatainer/condatainer/internal/artifact/capsule"
	"github.com/condatainer/condatainer/internal/artifact/compare"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/image/producer"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/registry"
	"github.com/condatainer/condatainer/internal/runtime/apptainer"
	"github.com/condatainer/condatainer/internal/runtime/usage"
	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
)

// ErrIncomplete reports that a restore did not make every pin available.
var ErrIncomplete = errors.New("restore is incomplete")

// ErrNotAcquirable reports an acquisition this build cannot perform.
var ErrNotAcquirable = errors.New("cannot acquire overlay")

// ErrJobsSubmitted reports that the restore handed work to the scheduler, so
// the project is not available yet. It is not a failure: re-running the restore
// after the jobs finish adopts what they published, and is also how a partly
// finished submission is resumed.
var ErrJobsSubmitted = errors.New("restore submitted scheduler jobs")

// Outcome is how one artifact was made available.
type Outcome string

const (
	// OutcomeAdopted found it already here.
	OutcomeAdopted Outcome = "adopted"
	// OutcomeBuilt rebuilt it from the vendored sources.
	OutcomeBuilt Outcome = "built"
	// OutcomeFetched downloaded it from a recorded remote.
	OutcomeFetched Outcome = "fetched"
	// OutcomeCopied copied it to a project path from where its name pin has it.
	OutcomeCopied Outcome = "copied"
)

// Result is one artifact that is now available, and how it got that way.
type Result struct {
	Artifact string
	Name     string
	// Identity is what the lock records; Found is what is actually there, set
	// only when an equivalent artifact stands in.
	Identity meta.KeyRef
	Found    meta.KeyRef
	Verdict  compare.Verdict
	Outcome  Outcome
	// Path is the absolute image, and Destination the project-relative path it
	// was required at, empty for a store-addressed artifact.
	Path        string
	Destination string
	Layout      store.Layout
	// Transient reports that this artifact was produced only to build something
	// else and no longer exists. --keep-build-deps installs it instead.
	Transient bool
	// Diffs name the inputs an equivalent artifact was built from differently
	// from the locked one. Empty for an exact match, and when the comparison
	// could not be made: it explains a substitution and gates nothing.
	Diffs []string
	// PayloadDrift reports a rebuild whose identity matches the lock's but whose
	// files do not: the recipe does not produce the same bytes twice.
	PayloadDrift bool
}

// Failure is one artifact that could not be made available.
type Failure struct {
	Artifact string
	Name     string
	Reason   string
	// Destination is the project path of a destination step, empty otherwise.
	Destination string
	// Diffs name the inputs that moved, when a result was produced and rejected.
	Diffs []string
	// Rejected is where a rejected result was kept, when it was kept.
	Rejected string

	// cancelled marks a build the user interrupted, which the build has reported.
	cancelled bool
}

// Blocked is one artifact that was never attempted because something beneath it
// failed. It is kept apart from Failure so one cause reads as one cause: a
// broken dependency produces a single failure and a list of what it stopped,
// rather than a failure per artifact with the real one buried among them.
type Blocked struct {
	Artifact string
	Name     string
	// Cause is the artifact that actually failed, which may lie further down
	// than this one's own edges.
	Cause string
	// Destination is the project path of a destination step, empty otherwise.
	Destination string
}

// Report is everything one restore did.
type Report struct {
	Root     string
	Match    Match
	Results  []Result
	Failures []Failure
	Blocked  []Blocked
	// Submitted are the rebuilds the scheduler will run. They are not results:
	// nothing is available until those jobs finish.
	Submitted []Submitted
	// Problems are planning failures: of the plan, which stop a restore before it acquires
	// anything, or of a step it skipped.
	Problems []string
	// Plan is the plan the run followed.
	Plan *Plan
}

// Complete reports whether every pin is now available. A submission is
// not completion: the artifact exists only once its job has run.
func (r *Report) Complete() bool {
	return len(r.Failures) == 0 && len(r.Blocked) == 0 && len(r.Problems) == 0 &&
		len(r.Submitted) == 0
}

// checkApptainer reports why no apptainer can run a rebuild. Tests replace it.
var checkApptainer = func() error {
	_, err := apptainer.Resolve(apptainer.Need{Overlays: true})
	return err
}

// Run makes every locked pin available, dependency-first.
//   - Atomicity is per artifact, not across the project.
//   - A later failure leaves earlier results in place; they are exact results someone can use, not a partial transaction to roll back, and re-running adopts them.
//   - A step the plan skips does not stop the others, and the restore is incomplete.
//   - With Options.Wait it waits for another run that holds where a step publishes, then plans again.
func Run(ctx context.Context, root string, l *lock.Lock, opts Options) (*Report, error) {
	if !opts.Wait {
		return run(ctx, root, l, opts)
	}
	for {
		if _, err := awaitHeld(ctx, root, l, opts); err != nil {
			return &Report{Root: root}, err
		}
		report, runErr := run(ctx, root, l, opts)
		if len(report.Failures) == 0 {
			return report, runErr
		}
		// Another run may have claimed a step after the wait.
		if waited, err := awaitHeld(ctx, root, l, opts); err != nil || !waited {
			return report, runErr
		}
	}
}

// run is one pass of Run.
func run(ctx context.Context, root string, l *lock.Lock, opts Options) (*Report, error) {
	ctx = build.WithInputOverrides(ctx, opts.Inputs)
	plan := Compute(root, l, opts)
	opts.Verified = plan.verified
	if plan.Runnable() && slices.ContainsFunc(plan.Steps, func(s Step) bool { return s.Action == ActionBuild && s.RequiresInput }) {
		asked, with, err := ask(ctx, root, l, opts)
		if err != nil {
			return &Report{Root: plan.Root, Match: plan.Match, Plan: plan}, err
		}
		plan, opts = asked, with
	}
	report := &Report{Root: plan.Root, Match: plan.Match, Problems: plan.AllProblems(), Plan: plan}
	warnUnusedInputs(ctx, plan, opts.Inputs)
	if !plan.Runnable() {
		return report, fmt.Errorf("%w: %s", ErrIncomplete, utils.Count(len(plan.Problems), "planning problem"))
	}
	// Said before any work starts, which may run for a long time.
	switch {
	case opts.shown:
		// The plan on screen was drawn before the replies, so only what they changed is left to say.
		for _, step := range plan.Steps {
			if opts.unanswered[step.Artifact] != "" {
				for _, problem := range step.Problems {
					logging.FromContext(ctx).Warn("Skipping " + step.Label() + ": " + problem)
				}
			}
		}
	case opts.Show != nil:
		if plan.Runnable() {
			show(ctx, root, plan, opts)
		}
	case plan.Work() > 0:
		for _, problem := range report.Problems {
			logging.FromContext(ctx).Warn("Skipping: " + problem)
		}
	}
	if opts.SubmitJobs && jobenv.IsInsideJob() {
		logging.FromContext(ctx).Info("Already inside a scheduler job, restoring locally", "kind", "note")
	}

	verified, problems := lock.Verify(root, l)
	if problems = lock.WithoutGaps(problems); len(problems) > 0 {
		// The one read of the directory after planning: a checkout that changed
		// since the plan must not be built from.
		for _, problem := range problems {
			report.Problems = append(report.Problems, problem.String())
		}
		return report, fmt.Errorf("%w: the checkout changed during planning", ErrIncomplete)
	}

	// Checked before the first step, so nothing is downloaded or submitted for a rebuild that cannot run.
	if slices.ContainsFunc(plan.Steps, func(s Step) bool { return s.Action == ActionBuild && len(s.Problems) == 0 }) {
		if err := checkApptainer(); err != nil {
			return report, fmt.Errorf("cannot rebuild an overlay: %w", err)
		}
	}

	// One directory for every build dependency this restore has to produce, removed
	// when it returns — on success, on failure, and on cancellation alike.
	scratch := &transientRoot{}
	defer scratch.remove()

	// Which rebuilds the scheduler runs, decided before the first step so a
	// build dependency knows whether it is produced here or inside a job.
	queue := planJobs(ctx, root, verified, plan, opts)

	// Where each artifact ended up, so a dependent mounts what was just made
	// rather than resolving its name again. The base pin is looked up by the
	// same map once its own step has run — reorderBaseFirst (plan.go) is what
	// guarantees that has already happened by the time anything else needs it.
	available := map[string]string{}
	// What gave each available artifact, for the project paths that take a copy.
	provided := map[string]*Result{}
	// The name pin's file is the one used. A project path is, when no name pin gave one.
	provide := func(step Step, result *Result) {
		if step.Destination == "" || available[step.Artifact] == "" {
			available[step.Artifact], provided[step.Artifact] = result.Path, result
		}
	}
	baseArtifact := plan.Base
	// Which artifacts cannot be attempted, mapped to the artifact that failed
	// beneath them. Blockage propagates, so a chain reports one cause.
	stopped := map[string]string{}
	var skipped int

	// Jobs are submitted as one graph, before the next step that does work here, so none waits for a build in the foreground.
	defer queue.release()
	submitGraph := func() {
		queue.submitGraph(ctx, func(step Step, submitted *Submitted, err error) {
			switch {
			case errors.Is(err, model.ErrParentNotSubmitted):
				cause := blockedBy(step, stopped, func(string) bool { return false })
				report.Blocked = append(report.Blocked, Blocked{
					Artifact: step.Artifact, Name: step.Name, Cause: cause, Destination: step.Destination})
				stopped[step.Artifact] = cause
			case err != nil:
				reason := fmt.Sprintf("cannot submit: %v", err)
				if errors.Is(err, model.ErrJobIDUnknown) {
					reason = err.Error()
				}
				report.Failures = append(report.Failures, Failure{Artifact: step.Artifact, Name: step.Name,
					Destination: step.Destination, Reason: reason})
				stopped[step.Artifact] = step.Artifact
			default:
				report.Submitted = append(report.Submitted, *submitted)
			}
		})
	}

	for _, step := range plan.Steps {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		key := stepKey(step)
		if len(step.Problems) > 0 {
			skipped++
			stopped[step.Artifact] = step.Artifact
			continue
		}
		// Produced inside a submitted job instead of here, together with the
		// dependent that needs it.
		if queue.deferred[key] {
			continue
		}
		if !queue.submit[key] && step.Action != ActionAdopt {
			submitGraph()
		}
		if cause := blockedBy(step, stopped, func(artifact string) bool {
			return available[artifact] != "" || queue.inJob(artifact)
		}); cause != "" {
			report.Blocked = append(report.Blocked, Blocked{
				Artifact: step.Artifact, Name: step.Name, Cause: cause, Destination: step.Destination})
			stopped[step.Artifact] = cause
			continue
		}
		// The job that builds the artifact makes its copies too.
		if step.Action == ActionCopy && queue.ids[step.Artifact] != "" {
			continue
		}
		if queue.submit[key] {
			entry, ok := verified.Entries[step.Artifact]
			if !ok {
				report.Failures = append(report.Failures, Failure{Artifact: step.Artifact,
					Name: step.Name, Destination: step.Destination, Reason: "the overlay is no longer vendored"})
				stopped[step.Artifact] = step.Artifact
				continue
			}
			submitted, result, failure := queue.prepare(root, entry, step, opts)
			switch {
			case failure != nil:
				failure.Destination = step.Destination
				report.Failures = append(report.Failures, *failure)
				stopped[step.Artifact] = step.Artifact
			case submitted != nil:
				report.Submitted = append(report.Submitted, *submitted)
			case result != nil:
				// Installed between planning and submission: adopted, not queued.
				report.Results = append(report.Results, *result)
				provide(step, result)
			}
			continue
		}
		var result *Result
		var failure *Failure
		if step.Action == ActionCopy {
			result, failure = copyToDestination(ctx, root, step, provided[step.Artifact])
		} else {
			result, failure = execute(ctx, root, verified, step, plan.Match, available, baseArtifact, scratch, opts)
		}
		// An interrupt is not a failure of this overlay, and the build or the download has told it.
		if failure != nil && (failure.cancelled || ctx.Err() != nil) {
			return report, context.Canceled
		}
		if failure != nil {
			failure.Destination = step.Destination
			report.Failures = append(report.Failures, *failure)
			stopped[step.Artifact] = step.Artifact
			continue
		}
		report.Results = append(report.Results, *result)
		provide(step, result)
	}
	submitGraph()
	switch {
	case ctx.Err() != nil:
		// Interrupted in the last step: no summary of what is incomplete.
		return report, ctx.Err()
	case skipped > 0 || len(report.Failures) > 0 || len(report.Blocked) > 0:
		return report, fmt.Errorf("%w: %s skipped, %d failed, %d blocked",
			ErrIncomplete, utils.Count(skipped, "overlay"), len(report.Failures), len(report.Blocked))
	case len(report.Submitted) > 0:
		return report, fmt.Errorf("%w: %s", ErrJobsSubmitted, utils.Count(len(report.Submitted), "job"))
	}
	return report, nil
}

// blockedBy names the artifact that failed or was skipped beneath this step, or "".
//   - A build is blocked by what it depends on and the root it runs over, and a copy by what it copies.
//   - An adopted or fetched artifact opens none of its dependencies, so one that could not be produced does not stop it — and pruning has usually dropped that dependency already.
//   - An artifact pinned in several places can fail at one of them and still be provided by another.
func blockedBy(step Step, stopped map[string]string, provided func(artifact string) bool) string {
	if step.Action != ActionBuild && step.Action != ActionCopy {
		return ""
	}
	for _, dependency := range step.needs() {
		if cause, ok := stopped[dependency]; ok && !provided(dependency) {
			return cause
		}
	}
	return ""
}

// transientRoot is the restore-scoped directory build dependencies are produced in,
// created on first use.
//
// It sits under the stable writable tmp root rather than $TMPDIR: several conda
// environments is more than node-local scratch holds, and a job sweep must not
// remove it while the restore is still mounting from it.
type transientRoot struct{ path string }

func (t *transientRoot) dir() (string, error) {
	if t.path != "" {
		return t.path, nil
	}
	base := config.GetWritableTmpDir()
	if err := utils.MkdirAllShared(base); err != nil {
		return "", err
	}
	path, err := os.MkdirTemp(base, "cnt-restore-deps-")
	if err != nil {
		return "", err
	}
	t.path = path
	return path, nil
}

func (t *transientRoot) remove() {
	if t.path != "" {
		os.RemoveAll(t.path) //nolint:errcheck
	}
}

func execute(ctx context.Context, root string, verified *lock.Verified, step Step, match Match,
	available map[string]string, baseArtifact string, scratch *transientRoot, opts Options) (*Result, *Failure) {

	entry, ok := verified.Entries[step.Artifact]
	if !ok {
		return nil, &Failure{Artifact: step.Artifact, Name: step.Name,
			Reason: "the overlay is no longer vendored"}
	}
	result := &Result{
		Artifact: step.Artifact, Name: step.Name, Identity: step.Identity,
		Found: step.Found, Destination: step.Destination, Verdict: compare.Exact,
	}
	if !step.Found.Empty() {
		result.Verdict = compare.Equivalent
	}

	switch step.Action {
	case ActionAdopt:
		result.Outcome, result.Path, result.Layout = OutcomeAdopted, step.Path, step.Layout
		if !step.Found.Empty() {
			result.Diffs = substituteDiffs(ctx, entry, step)
		}
		return result, nil
	case ActionFetch:
		usage.Worked()
		return fetch(ctx, root, entry, step, match, opts, result)
	}
	usage.Worked()
	return rebuild(ctx, root, entry, step, match, available, baseArtifact, scratch, opts, result)
}

// rebuild produces one artifact from its vendored sources and puts it where its
// role says: a project destination, an images root, or the restore's transient
// directory when nothing pinned it.
func rebuild(ctx context.Context, root string, entry *lock.Entry, step Step, match Match,
	available map[string]string, baseArtifact string, scratch *transientRoot, opts Options, result *Result) (*Result, *Failure) {

	fail := func(format string, args ...any) *Failure {
		return &Failure{Artifact: step.Artifact, Name: step.Name, Reason: fmt.Sprintf(format, args...)}
	}

	deps, err := dependencyPaths(entry, available)
	if err != nil {
		return nil, fail("%v", err)
	}

	// A project path is a target two restores can race for, and the one a
	// submitted job was sent to produce. The guard serializes them and is what
	// the job adopts, by the job ID whoever submitted it recorded. A store
	// artifact is guarded by its own transaction instead.
	if step.Destination != "" {
		destination := filepath.Join(root, filepath.FromSlash(step.Destination))
		if err := utils.MkdirAllShared(filepath.Dir(destination)); err != nil {
			return nil, fail("%v", err)
		}
		guard, err := producer.AcquireLocal(destination)
		if err != nil {
			return nil, fail("%v", err)
		}
		defer guard.Release() //nolint:errcheck
	}

	transient := isTransient(step, opts)
	var staging string
	if transient {
		// Produced inside the restore's own directory, so it survives until every
		// dependent has mounted it and goes when the restore does. Named for the
		// artifact rather than randomly: the tree is what someone reads when a
		// build fails, and one entry per identity cannot collide within a restore.
		dir, dirErr := scratch.dir()
		if dirErr != nil {
			return nil, fail("cannot create a directory for build dependencies: %v", dirErr)
		}
		staging = filepath.Join(dir, capsule.EntryName(entry.Manifest.Name, entry.Identity.Digest()))
		if err = utils.MkdirAllShared(staging); err != nil {
			return nil, fail("cannot create a staging directory: %v", err)
		}
	} else {
		if staging, err = os.MkdirTemp(stagingDir(root, step), ".cnt-restore-"); err != nil {
			return nil, fail("cannot create a staging directory: %v", err)
		}
		defer os.RemoveAll(staging) //nolint:errcheck
	}
	output := filepath.Join(staging, "artifact.sqf")

	log := logging.FromContext(ctx)
	var buildErr error
	for attempt, condaSource := range condaSources(entry, entry.Sources, match) {
		if attempt > 0 {
			// A fresh output: the locked build refuses an occupied one, and the
			// failed attempt may have left something behind.
			output = filepath.Join(staging, fmt.Sprintf("artifact-%d.sqf", attempt))
			log.Info("Retrying the Conda replay from the recorded environment", "kind", "note",
				"name", step.Name, "source", condaSource, "err", buildErr)
		}
		object, err := build.NewLockedObject(ctx, build.LockedSpec{
			Manifest:    entry.Manifest,
			Sources:     entry.Sources,
			Deps:        deps,
			Output:      output,
			Label:       shownAt(root, step),
			Answers:     opts.Answers[step.Artifact],
			CondaSource: condaSource,
			// Empty for an os/def rebuild (never read) and for the base pin's
			// own step (nothing is available for it yet); a conda or script
			// build takes the project's locked root over the configured
			// default_distro.
			Base: available[baseArtifact],
		})
		if err != nil {
			return nil, fail("%v", err)
		}
		log.Info("Rebuilding from the lock", "kind", "note",
			"name", step.Name, "identity", step.Identity.Digest())
		if buildErr = object.Build(ctx, false); buildErr == nil {
			break
		}
		if ctx.Err() != nil {
			break
		}
	}
	if buildErr != nil {
		failure := fail("rebuild failed: %v", buildErr)
		failure.cancelled = errors.Is(buildErr, build.ErrBuildCancelled)
		return nil, failure
	}

	verdict, diffs, err := verify(entry, output, match)
	if err != nil {
		return nil, fail("cannot verify the rebuilt overlay: %v", err)
	}
	if verdict != compare.Exact && verdict != compare.Equivalent {
		return nil, reject(ctx, root, step, transient, opts, output, verdict, diffs)
	}
	result.Verdict = verdict
	result.Outcome = OutcomeBuilt
	if verdict == compare.Equivalent {
		result.Diffs = diffs
	}
	result.PayloadDrift = verdict == compare.Exact && payloadDrifted(entry, output)

	if transient {
		result.Path, result.Transient = output, true
		return result, nil
	}
	if step.Destination != "" {
		path, err := placeAt(ctx, filepath.Join(root, filepath.FromSlash(step.Destination)), output)
		if err != nil {
			return nil, fail("%v", err)
		}
		result.Path = path
		log.Info(shownAt(root, step)+" installed", "kind", "success")
		return result, nil
	}

	candidate, err := install(root, entry, step, opts, output)
	if err != nil {
		return nil, fail("cannot install: %v", err)
	}
	result.Path, result.Layout = candidate.Path, candidate.Layout
	if candidate.Identity != entry.Identity {
		result.Found = candidate.Identity
	}
	where := " installed"
	if result.Layout != store.LayoutFlat {
		where = " installed in the store"
	}
	log.Info(step.Name+where+config.LayerNote(result.Path), "kind", "success")
	return result, nil
}

// shownAt is what messages call a step: its project path from the working directory, else its name.
func shownAt(root string, step Step) string {
	if step.Destination == "" {
		return step.Name
	}
	return utils.WorkingPath(filepath.Join(root, filepath.FromSlash(step.Destination)))
}

// payloadDrifted reports whether a rebuilt artifact's payload key differs from
// the one the lock's manifest recorded. Either side without a key says nothing.
func payloadDrifted(entry *lock.Entry, path string) bool {
	want := entry.Manifest.Keys.Payload
	if want.Empty() {
		return false
	}
	got, err := meta.ReadManifest(path)
	if err != nil || got.Keys.Payload.Empty() {
		return false
	}
	return got.Keys.Payload != want
}

// substituteDiffs names how an installed equivalent artifact differs from the locked one.
//   - It reads the artifact's own records, so it costs an extraction and is only asked for when something stands in.
//   - A failure gives no diffs rather than failing the restore: this explains a substitution and decides nothing.
func substituteDiffs(ctx context.Context, entry *lock.Entry, step Step) []string {
	_, diffs, err := verify(entry, step.Path, MatchEquivalence)
	if err != nil {
		logging.FromContext(ctx).Debug("could not compare the substitute", "name", step.Name, "err", err)
		return nil
	}
	return diffs
}

// isTransient reports that a rebuild is scaffolding: a closure node no pin
// names, produced only so its dependent can be built.
//
// Nothing asked for it by name, and nothing needs it afterwards — an artifact
// bakes its inputs in, so a dependency image is needed to rebuild it and never
// to use it. --keep-build-deps installs it through the ordinary rule instead.
func isTransient(step Step, opts Options) bool {
	return !step.Direct && step.Destination == "" && !opts.KeepBuildDeps
}

// stagingDir picks where a rebuild is staged so publication is a rename on one
// filesystem. A project destination stages beside itself; a store-bound
// artifact stages in the configured temporary root, since where it lands is not
// known until the transaction picks it.
func stagingDir(root string, step Step) string {
	if step.Destination == "" {
		return ""
	}
	dir := filepath.Dir(filepath.Join(root, filepath.FromSlash(step.Destination)))
	if err := utils.MkdirAllShared(dir); err != nil {
		return ""
	}
	return dir
}

// dependencyPaths pairs each manifest edge with the image that satisfied it, in the manifest's own order.
//   - Order is the contract: the rebuild re-derives its edges from what it mounts, so a different order produces a different identity rather than a wrong artifact.
//   - Nothing is resolved by name — every path came from a completed step.
func dependencyPaths(entry *lock.Entry, available map[string]string) ([]build.LockedDep, error) {
	var deps []build.LockedDep
	for _, dep := range entry.Manifest.Dependencies {
		artifact := lock.EntryPath(capsule.EntryName(dep.Name, dep.Identity.Digest()))
		path, ok := available[artifact]
		if !ok {
			return nil, fmt.Errorf("dependency %s was not restored before its dependent", dep.Name)
		}
		deps = append(deps, build.LockedDep{Name: dep.Name, Identity: dep.Identity, Path: path})
	}
	return deps, nil
}

// condaSources is the vendored Conda exports to replay, in the order worth trying.
// Every other build type gets one empty entry: the source it already has.
//
//   - explicit.txt is first: exact package URLs, the only input that reproduces the recorded identity.
//   - environment.yml is second, under MatchEquivalence, when those URLs have rotted.
//   - It pins every transitive package exactly, so a solve differs only in build strings, which the equivalence key tolerates.
//   - There is no third tier: re-solving the original request changes both keys, which is a re-pin.
func condaSources(entry *lock.Entry, sources map[string][]byte, match Match) []string {
	if entry.Manifest.BuildType != meta.BuildTypeConda {
		return []string{""}
	}
	ordered := []string{conda.ExplicitFileName}
	if match.Normalize() == MatchEquivalence {
		if _, ok := sources[conda.EnvironmentFileName]; ok {
			ordered = append(ordered, conda.EnvironmentFileName)
		}
	}
	return ordered
}

// verify reads what was produced and reports how it relates to the lock.
func verify(entry *lock.Entry, path string, match Match) (compare.Verdict, []string, error) {
	got, err := compare.Read(path)
	if err != nil {
		return compare.Unverifiable, nil, err
	}
	want := compare.Artifact{
		Name: entry.Manifest.Name, Type: entry.Manifest.Type,
		Arch: entry.Manifest.Platform.Arch, Format: entry.Manifest.BuildType,
		// Digest(), not SHA256: compare.Read reports what it regenerated as
		// "sha256:<hex>", and a bare hex here compares unequal to every artifact.
		Identity: entry.Identity.Digest(), Equiv: entry.Equiv.Digest(),
		IdentityScheme: entry.Identity.Scheme, EquivScheme: entry.Equiv.Scheme,
		Dependencies: entry.Manifest.Dependencies,
	}.WithModel(entry.Model)
	outcome := compare.Compare(want, got)
	diffs := make([]string, 0, len(outcome.Diffs))
	for _, diff := range outcome.Diffs {
		diffs = append(diffs, diff.String())
	}
	if outcome.Reason != "" {
		diffs = append(diffs, outcome.Reason)
	}
	// Under MatchIdentity an equivalent result is not acceptable, but it is
	// still worth naming as equivalent rather than as merely different.
	if outcome.Verdict == compare.Equivalent && match.Normalize() == MatchIdentity {
		return compare.Different, append(diffs,
			"the rebuild is equivalent but not identical, and the project requires identity"), nil
	}
	return outcome.Verdict, diffs, nil
}

// reject records a result that does not answer the lock. It is never installed under
// the locked name or renamed into a project destination: that substitution is what a
// lock prevents.
//
//   - A store-bound result is kept under its own true identity, so the remedy is `project pin`, not a manual rebuild.
//   - A project destination has no such address, and a build dependency was never kept, so both are dropped with the staging directory.
func reject(ctx context.Context, root string, step Step, transient bool, opts Options, output string,
	verdict compare.Verdict, diffs []string) *Failure {

	failure := &Failure{Artifact: step.Artifact, Name: step.Name, Diffs: diffs,
		Reason: fmt.Sprintf("the rebuild is %s, not the locked overlay", verdict)}
	if step.Destination != "" || transient {
		return failure
	}
	produced, err := compare.Read(output)
	if err != nil {
		return failure
	}
	identity := produced.IdentityRef()
	candidate, err := store.InstallFile(produced.Name, identity, output, opts.storeOptions(root, step, meta.KeyRef{}))
	if err != nil {
		logging.FromContext(ctx).Debug("could not keep the rejected rebuild", "name", step.Name, "err", err)
		return failure
	}
	failure.Rejected = candidate.Path
	failure.Reason += fmt.Sprintf("; it was kept as %s, which `condatainer project pin` can pin",
		identity.Digest())
	return failure
}

// fetch acquires one artifact from the exact locations the lock recorded, in order, and puts the result where the step's role says.
//   - It never searches: every repository and digest came from the lock.
//   - A location that no longer resolves is skipped.
//   - Every location failing is an acquisition fault reporting what each said, not a silent build; `--no-prebuilt` asks for the build.
func fetch(ctx context.Context, root string, entry *lock.Entry, step Step, match Match, opts Options, result *Result) (*Result, *Failure) {
	log := logging.FromContext(ctx)
	fail := func(format string, args ...any) *Failure {
		return &Failure{Artifact: step.Artifact, Name: step.Name, Reason: fmt.Sprintf(format, args...)}
	}

	var attempts []string
	for _, remote := range step.Remotes {
		where := remote.Repository + "@" + remote.ManifestDigest
		path, err := fetchFrom(ctx, root, entry, step, match, opts, remote)
		if err == nil {
			log.Info("Fetched", "kind", "note", "name", step.Name, "from", where)
			result.Outcome = OutcomeFetched
			result.Path = path.Path
			result.Layout = path.Layout
			if !path.Identity.Empty() && path.Identity != entry.Identity {
				result.Found = path.Identity
			}
			return result, nil
		}
		if ctx.Err() != nil {
			return nil, fail("%v", ctx.Err())
		}
		log.Debug("remote did not serve the overlay", "name", step.Name, "from", where, "err", err)
		attempts = append(attempts, fmt.Sprintf("%s: %v", where, err))
	}
	// Distinct from "nothing was recorded", which the planner turns into a build
	// rather than routing here at all — so this reports the acquisition fault and
	// names the flag that asks for the build, instead of quietly taking it.
	if step.Unbuildable {
		return nil, fail("%v: no recorded remote served %s (%s); it is a snapshot, so a registry copy is the only thing that can produce it",
			ErrNotAcquirable, step.Identity.Digest(), strings.Join(attempts, "; "))
	}
	return nil, fail("%v: no recorded remote served %s (%s); use --no-prebuilt to build from source instead",
		ErrNotAcquirable, step.Identity.Digest(), strings.Join(attempts, "; "))
}

// fetched is where one successful fetch landed.
type fetched struct {
	Path     string
	Layout   store.Layout
	Identity meta.KeyRef
}

// fetchFrom resolves one recorded location, checks it before spending the bytes, downloads it, and publishes it.
//   - The identity is compared against the lock at the manifest, so a re-pointed digest is refused having transferred nothing.
//   - The store transaction checks again after assembly, from the payload's regenerated keys.
func fetchFrom(ctx context.Context, root string, entry *lock.Entry, step Step, match Match, opts Options, remote lock.Remote) (fetched, error) {
	base, repo, err := registry.SplitCoordinate(remote.Repository)
	if err != nil {
		return fetched{}, err
	}
	desc, annotations, err := registry.ResolveArtifact(ctx, base, repo, remote.ManifestDigest)
	if err != nil {
		return fetched{}, err
	}
	if err := registry.Check(annotations, registry.Want{Name: entry.Manifest.Name}); err != nil {
		return fetched{}, err
	}
	if err := acceptable(entry, match, registry.Identity(annotations), registry.Equiv(annotations)); err != nil {
		return fetched{}, err
	}

	if step.Destination != "" {
		return fetchToDestination(ctx, root, entry, step, match, base, repo, desc, annotations)
	}
	return fetchToStore(ctx, root, entry, step, opts, base, repo, desc, annotations)
}

// acceptable reports whether the keys a published manifest advertises satisfy the lock under the active mode, before anything is downloaded.
//   - Under identity only the recorded build will do.
//   - Under equivalent a matching equivalence substitutes, but an exact match still wins where a location offers it, since remotes are tried in order.
func acceptable(entry *lock.Entry, match Match, identity, equiv meta.KeyRef) error {
	if identity == entry.Identity {
		return nil
	}
	if match == MatchIdentity {
		return fmt.Errorf("%w: it publishes %s, the lock pins %s",
			registry.ErrMismatch, describeKey(identity), entry.Identity.Digest())
	}
	if equiv.Empty() || equiv != entry.Equiv {
		return fmt.Errorf("%w: it publishes equivalence %s, the lock pins %s",
			registry.ErrMismatch, describeKey(equiv), entry.Equiv.Digest())
	}
	return nil
}

func describeKey(k meta.KeyRef) string {
	if k.Empty() {
		return "no key"
	}
	return k.Digest()
}

// fetchToStore downloads into a store transaction's staging path and publishes
// it through the ordinary destination rule: the flat name when it is free, the
// store when it is not.
//
// Commit is what verifies the payload against the lock, from the bytes rather
// than from what the registry claimed about them.
func fetchToStore(ctx context.Context, root string, entry *lock.Entry, step Step, opts Options, base, repo string,
	desc ocispec.Descriptor, annotations map[string]string) (fetched, error) {

	tx, err := store.Begin(entry.Manifest.Name, entry.Identity, opts.storeOptions(root, step, entry.Equiv))
	if err != nil {
		return fetched{}, err
	}
	if !tx.Reserved() {
		// Somebody published the exact identity between planning and here.
		candidate, err := tx.Commit()
		if err != nil {
			return fetched{}, err
		}
		return fetched{Path: candidate.Path, Layout: candidate.Layout, Identity: candidate.Identity}, nil
	}
	if err := registry.Fetch(ctx, base, repo, desc, annotations, tx.Prepared); err != nil {
		tx.Abort()
		return fetched{}, err
	}
	candidate, err := tx.Commit()
	if err != nil {
		return fetched{}, err
	}
	return fetched{Path: candidate.Path, Layout: candidate.Layout, Identity: candidate.Identity}, nil
}

// fetchToDestination downloads a project-path artifact beside where it belongs and
// renames it into place. It never touches the images roots: a copy there is not a
// substitute, because the project mounts from the destination.
func fetchToDestination(ctx context.Context, root string, entry *lock.Entry, step Step, match Match,
	base, repo string, desc ocispec.Descriptor, annotations map[string]string) (fetched, error) {

	destination := filepath.Join(root, filepath.FromSlash(step.Destination))
	if err := utils.MkdirAllShared(filepath.Dir(destination)); err != nil {
		return fetched{}, err
	}
	guard, err := producer.AcquireLocal(destination)
	if err != nil {
		return fetched{}, err
	}
	defer guard.Release() //nolint:errcheck

	staged := producer.PreparedPath(destination, guard.Info())
	_ = os.Remove(staged)
	if err := registry.Fetch(ctx, base, repo, desc, annotations, staged); err != nil {
		os.Remove(staged) //nolint:errcheck
		return fetched{}, err
	}
	// From the payload, not from the annotations that got us here: a publisher
	// whose manifest disagrees with its own bytes must fail before the project
	// mounts them.
	verdict, diffs, err := verify(entry, staged, match)
	if err != nil {
		os.Remove(staged) //nolint:errcheck
		return fetched{}, fmt.Errorf("cannot verify the fetched overlay: %w", err)
	}
	if verdict != compare.Exact && verdict != compare.Equivalent {
		os.Remove(staged) //nolint:errcheck
		return fetched{}, fmt.Errorf("the fetched overlay is %s: %s", verdict, strings.Join(diffs, "; "))
	}
	path, err := placeAt(ctx, destination, staged)
	if err != nil {
		os.Remove(staged) //nolint:errcheck
		return fetched{}, err
	}
	return fetched{Path: path}, nil
}

// copyToDestination copies what source, the result that provides the artifact, has to step's project path.
//   - The copy is written beside the path and renamed into place, so a partial one is never there.
//   - The source is locked while it is read, so nothing removes it.
func copyToDestination(ctx context.Context, root string, step Step, source *Result) (*Result, *Failure) {
	fail := func(err error) *Failure {
		return &Failure{Artifact: step.Artifact, Name: step.Name,
			Reason: fmt.Sprintf("cannot copy to %s: %v", step.Destination, err)}
	}
	if source == nil {
		return nil, fail(fmt.Errorf("%s is not available", step.Name))
	}
	usage.Worked()
	destination := filepath.Join(root, filepath.FromSlash(step.Destination))
	if err := utils.MkdirAllShared(filepath.Dir(destination)); err != nil {
		return nil, fail(err)
	}
	guard, err := producer.AcquireLocal(destination)
	if err != nil {
		return nil, fail(err)
	}
	defer guard.Release() //nolint:errcheck
	reading, err := image.AcquireLock(source.Path, false)
	if err != nil {
		return nil, fail(err)
	}
	defer reading.Close() //nolint:errcheck

	logging.FromContext(ctx).Info("Copying to the project path", "kind", "note",
		"name", step.Name, "path", step.Destination)
	staged := producer.PreparedPath(destination, guard.Info())
	defer os.Remove(staged) //nolint:errcheck
	if err := copyFile(ctx, source.Path, staged); err != nil {
		return nil, fail(err)
	}
	path, err := placeAt(ctx, destination, staged)
	if err != nil {
		return nil, fail(err)
	}
	result := *source
	result.Outcome, result.Path, result.Destination, result.Layout = OutcomeCopied, path, step.Destination, ""
	return &result, nil
}

// copyFile writes src to a new dst, and stops when ctx is done.
func copyFile(ctx context.Context, src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close() //nolint:errcheck
	_ = os.Remove(dst)
	out, err := utils.CreateFileWritable(dst)
	if err != nil {
		return err
	}
	for err == nil {
		if err = ctx.Err(); err == nil {
			_, err = io.CopyN(out, in, 16<<20)
		}
	}
	if err == io.EOF {
		err = out.Sync()
	}
	return errors.Join(err, out.Close())
}

// install publishes a store-addressed artifact through the destination rule:
// the flat name when it is free, the store when it is not — or when the plan
// has already given that name to a pin.
func install(root string, entry *lock.Entry, step Step, opts Options, output string) (store.Candidate, error) {
	return store.InstallFile(entry.Manifest.Name, entry.Identity, output, opts.storeOptions(root, step, entry.Equiv))
}

// placeAt publishes a project destination by rename, refusing to overwrite
// anything that is not a plain file this restore may replace. A file in use or
// write-protected is refused.
//
// A symlink is refused rather than followed: it points somewhere the project
// does not describe, and replacing what it points at would write outside the
// checkout.
func placeAt(ctx context.Context, destination, output string) (string, error) {
	if info, err := os.Lstat(destination); err == nil {
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			return "", fmt.Errorf("%s is a symlink", destination)
		case !info.Mode().IsRegular():
			return "", fmt.Errorf("%s is not a regular file", destination)
		case !strings.HasSuffix(destination, ".sqf"):
			return "", fmt.Errorf("%s is not a .sqf", destination)
		}
		// The file is replaced, not merged: say so rather than losing someone's
		// hand-placed overlay silently. Not a refusal — a drifted project could
		// then be repaired only by deleting the file first.
		logging.FromContext(ctx).Warn("Replacing the file already at this project path",
			"path", destination)
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if err := utils.MkdirAllShared(filepath.Dir(destination)); err != nil {
		return "", err
	}
	if err := image.Replace(output, destination); err != nil {
		return "", fmt.Errorf("cannot publish %s: %w", destination, err)
	}
	utils.ShareWithParentGroup(destination)
	return destination, nil
}

// warnUnusedInputs says of each --input that no rebuild of the plan reads: the overlay that declares it is installed, or is not rebuilt.
func warnUnusedInputs(ctx context.Context, plan *Plan, overrides []build.InputOverride) {
	for _, o := range overrides {
		var declaring, building int
		var held Step
		seen := map[string]bool{}
		for _, step := range plan.Steps {
			if !slices.Contains(step.Inputs, o.Name) {
				continue
			}
			if !seen[step.Artifact] {
				seen[step.Artifact] = true
				declaring++
				held = step
			}
			if step.Action == ActionBuild {
				building++
			}
		}
		if declaring == 1 && building == 0 {
			why := "is not rebuilt"
			if held.Action == ActionAdopt {
				why = "is installed"
			}
			logging.FromContext(ctx).Warn(fmt.Sprintf("--input %s was not used: %s %s", o.Name, held.Name, why))
		}
	}
}
