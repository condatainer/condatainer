package build

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/registry"
	"github.com/condatainer/condatainer/internal/runtime/usage"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/scheduler/jobscript"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
)

// BuildGraph turns a solved dependency plan into build work: a BuildObject per
// missing node, in dependency-first order, split into localBuilds and
// schedulerBuilds.
type BuildGraph struct {
	graph           map[string]*BuildObject // All build objects by name/version
	order           []*BuildObject          // The plan's nodes, dependencies first
	localBuilds     []*BuildObject          // Builds to run locally (no scheduler)
	schedulerBuilds []*BuildObject          // Builds to submit via scheduler
	jobIDs          map[string]string       // Job IDs for scheduler builds (name/version -> job ID)
	resolved        map[string]string       // each #DEP: as written to the node the plan resolved it to
	scheduler       model.Client            // Active scheduler (SLURM, PBS, etc.)

	// Config
	ctx        context.Context
	imagesDir  string
	submitJobs bool // Whether to actually submit scheduler jobs
	update     bool // If true, rebuild all overlays even if already installed

	// jobFlags are the create flags that change what a build produces or where it
	// lands, repeated on every submitted job's command line.
	jobFlags []string
	// depJobFlags replace jobFlags for a node that is not a file, when set.
	depJobFlags []string
}

// SetJobFlags sets the flags every submitted job's create command carries, as
// separate arguments.
func (bg *BuildGraph) SetJobFlags(flags []string) { bg.jobFlags = flags }

// SetDependencyJobFlags sets other flags for the jobs that build what a file declares.
func (bg *BuildGraph) SetDependencyJobFlags(flags []string) { bg.depJobFlags = flags }

// jobFlagsFor are the flags the job that builds obj carries.
func (bg *BuildGraph) jobFlagsFor(obj *BuildObject) []string {
	if !obj.fromFile && bg.depJobFlags != nil {
		return bg.depJobFlags
	}
	return bg.jobFlags
}

// NewBuildGraph creates a BuildGraph from a list of BuildObjects.
// A dependency's overlay is stored in imagesDir regardless of type.
func NewBuildGraph(ctx context.Context, buildObjects []*BuildObject, imagesDir string, submitJobs bool, update bool) (*BuildGraph, error) {
	bg := &BuildGraph{
		graph:           make(map[string]*BuildObject),
		localBuilds:     []*BuildObject{},
		schedulerBuilds: []*BuildObject{},
		jobIDs:          make(map[string]string),
		ctx:             ctx,
		imagesDir:       imagesDir,
		submitJobs:      submitJobs,
		update:          update,
	}

	log := logging.FromContext(ctx)

	// Assign scheduler if job submission is enabled and we're not inside a job
	if submitJobs {
		if jobenv.IsInsideJob() {
			log.Info("Already inside a scheduler job, all builds will run locally", "kind", "note")
		} else if sched := scheduler.ActiveScheduler(); sched != nil {
			bg.scheduler = sched
			log.Debug("using scheduler", "type", sched.Kind().Type, "binary", sched.Bin())
		} else {
			log.Warn("No scheduler detected, all builds will run locally")
		}
	}

	// Seed graph with provided build objects
	roots := make([]string, 0, len(buildObjects))
	hidden := map[string]bool{}
	for _, obj := range buildObjects {
		bg.graph[obj.NameVersion()] = obj
		roots = append(roots, obj.NameVersion())
		if update || obj.StoreOverflow() {
			// A root being rebuilt, or filed beside the installed name, must
			// resolve as missing, or the walk stops at it and never reaches what
			// it needs.
			hidden[obj.NameVersion()] = true
		}
	}

	if err := bg.resolvePlan(ctx, roots, hidden); err != nil {
		return nil, err
	}

	return bg, nil
}

// InstalledVersions reports the versions of name already built, as the Have the
// catalog resolver — and catalog.SolveName — asks with. The version is the
// last segment and nothing deeper counts. hidden drops entries the graph
// intends to rebuild, as --update does; pass nil outside a build graph.
func InstalledVersions(hidden map[string]bool) module.Have {
	return func(name string) []string { return versionsIn(getInstalledOverlays(), hidden, name) }
}

// VersionsOf is InstalledVersions over the overlay names that are the keys of names.
func VersionsOf[V any](names map[string]V) module.Have {
	return func(name string) []string { return versionsIn(names, nil, name) }
}

func versionsIn[V any](names map[string]V, hidden map[string]bool, name string) []string {
	prefix := name + "/"
	var out []string
	for key := range names {
		version, ok := strings.CutPrefix(key, prefix)
		if !ok || version == "" || strings.Contains(version, "/") || hidden[key] {
			continue
		}
		out = append(out, version)
	}
	return out
}

// resolvePlan expands the seeded roots into a dependency-first build order and
// splits it into local and scheduler work. Resolution runs over the catalog
// index alone, before any recipe is fetched or temp file written.
func (bg *BuildGraph) resolvePlan(ctx context.Context, roots []string, hidden map[string]bool) error {
	cat, err := config.OpenCatalog(ctx)
	if err != nil {
		return err
	}
	// A channel:: root is conda's: no recipe answers for it, and it has no #DEP:.
	var order, fromFiles []*BuildObject
	var named []string
	var files []fileRoot
	ordered := map[string]bool{}
	for _, name := range roots {
		switch obj := bg.graph[name]; {
		case obj.fromFile:
			fromFiles = append(fromFiles, obj)
			// One whose overlay is there builds nothing, so nothing is installed for it.
			if !bg.installedAlready(obj) {
				files = append(files, fileRoot{name, obj.Dependencies()})
			}
		case obj.condaChannelPkg == "":
			named = append(named, name)
		case !ordered[name]:
			ordered[name] = true
			order = append(order, obj)
		}
	}
	plan, err := resolveDeps(ctx, cat, named, InstalledVersions(hidden), files...)
	if err != nil {
		return err
	}

	bg.resolved = plan.Resolved
	for _, node := range plan.Order {
		name := node.Name()
		// Two #DEP: lines written differently may resolve to one release.
		if ordered[name] {
			continue
		}
		ordered[name] = true
		obj, seeded := bg.graph[name]
		if !seeded {
			// Installed and not a root: nothing to build. It is mounted into
			// the dependent's build, which is the only thing a #DEP: does.
			if node.Installed != "" {
				continue
			}
			obj, err = NewBuildObject(ctx, name, false, bg.imagesDir, false)
			if err != nil {
				return fmt.Errorf("dependency %s: %w", name, err)
			}
			bg.graph[name] = obj
		}
		order = append(order, obj)
	}
	// A file comes after what it declares.
	order = append(order, fromFiles...)

	// Settled before the split below: a node with a prebuilt to pull is local
	// work, whatever its recipe would ask of a scheduler.
	for _, obj := range order {
		if bg.installedAlready(obj) {
			continue
		}
		planned, known := bg.dependencyPlan(obj)
		obj.plannedDeps = planned
		if err := obj.planPrebuilt(ctx, known); err != nil {
			return err
		}
	}
	order = bg.pruneDependencies(order, roots)
	bg.order = order

	bg.splitWork(order, bg.submitJobs && bg.scheduler != nil)
	return nil
}

// splitWork sends each node of order, dependencies first, to the scheduler or to the foreground.
//   - A node goes to the scheduler when it asks for it and jobs can be submitted, and a pulled node never does.
//   - A node that waits for a dependency that is a job is a job too, queued behind it. Every foreground build runs before any job is submitted, so it would find that dependency missing.
//   - A node this process already submitted stays a job.
func (bg *BuildGraph) splitWork(order []*BuildObject, canSubmit bool) {
	jobs := make(map[string]bool)
	for _, obj := range order {
		pull := obj.prebuilt.choice == prebuiltPull
		scheduled := obj.submittedJob() != "" || canSubmit && !pull && (obj.RequiresScheduler() || bg.waitsForJob(obj, jobs))
		if scheduled {
			bg.schedulerBuilds = append(bg.schedulerBuilds, obj)
			jobs[obj.NameVersion()] = true
		} else {
			if !canSubmit && !pull && obj.asksForJob() && !config.IsInsideContainer() {
				scheduler.WarnUnusable()
			}
			bg.localBuilds = append(bg.localBuilds, obj)
		}
	}
}

// waitsForJob reports whether obj can be a job and one of its dependencies in the graph is.
func (bg *BuildGraph) waitsForJob(obj *BuildObject, jobs map[string]bool) bool {
	return obj.submitJob && slices.ContainsFunc(bg.graphDependencies(obj), func(dep string) bool { return jobs[dep] })
}

// dependencyPlan returns what obj's dependencies will contribute to its
// equivalence, for those not installed yet, and whether every dependency's
// contribution is known: installed with keys, or planned. A dependency neither
// installed nor planned leaves obj undecided.
func (bg *BuildGraph) dependencyPlan(obj *BuildObject) (map[string]plannedDep, bool) {
	planned := make(map[string]plannedDep)
	for _, raw := range obj.Dependencies() {
		requested := raw
		if !module.IsPathDep(raw) {
			parsed, err := module.ParseDep(raw)
			if err != nil {
				continue
			}
			requested = parsed.NameVersion()
		}
		if depObj, inGraph := bg.graph[bg.nodeName(raw)]; inGraph && !bg.installedAlready(depObj) {
			dep, ok := depObj.plannedAs()
			if !ok {
				return nil, false
			}
			planned[requested] = dep
			continue
		}
		paths, err := dependencyOverlays([]string{raw})
		if err != nil || paths[0] == "" {
			return nil, false
		}
		if _, err := meta.ReadManifest(paths[0]); err != nil {
			return nil, false
		}
	}
	return planned, true
}

// pruneDependencies drops the nodes only a pulled node depended on. A pull opens
// none of its build dependencies, so installing them is left to the user; a
// dependency a root or a node that builds needs stays.
func (bg *BuildGraph) pruneDependencies(order []*BuildObject, roots []string) []*BuildObject {
	needed := make(map[string]bool, len(order))
	for _, name := range roots {
		needed[name] = true
	}
	for i := len(order) - 1; i >= 0; i-- {
		obj := order[i]
		if !needed[obj.NameVersion()] || obj.prebuilt.choice == prebuiltPull {
			continue
		}
		for _, dep := range bg.graphDependencies(obj) {
			needed[dep] = true
		}
	}
	kept := make([]*BuildObject, 0, len(order))
	for _, obj := range order {
		if !needed[obj.NameVersion()] {
			obj.pruned = true
			continue
		}
		if obj.prebuilt.choice == prebuiltPull {
			for _, dep := range bg.graphDependencies(obj) {
				if !needed[dep] {
					obj.prunedDeps = append(obj.prunedDeps, dep)
				}
			}
		}
		kept = append(kept, obj)
	}
	return kept
}

// nodeName is the graph node a dependency of a build is: the release the plan resolved it to, else its name/version as written, else a path as given.
func (bg *BuildGraph) nodeName(raw string) string {
	if module.IsPathDep(raw) {
		return raw
	}
	parsed, err := module.ParseDep(raw)
	if err != nil {
		return raw
	}
	if name, ok := bg.resolved[parsed.String()]; ok {
		return name
	}
	return parsed.NameVersion()
}

// graphDependencies names the dependencies of obj that are nodes of this graph.
func (bg *BuildGraph) graphDependencies(obj *BuildObject) []string {
	var out []string
	for _, raw := range obj.Dependencies() {
		name := bg.nodeName(raw)
		if depObj, ok := bg.graph[name]; ok && !bg.installedAlready(depObj) {
			out = append(out, name)
		}
	}
	return out
}

// resolveBase satisfies the implicit edge from every script and Conda build to
// the base image it runs inside, building it first if missing. Runs before any
// node; a definition-only plan resolves nothing here.
func (bg *BuildGraph) resolveBase(ctx context.Context) error {
	var dependents []*BuildObject
	for _, obj := range bg.graph {
		// A pull, and a node dropped for one, never runs in the base; a pull
		// that falls back to a build resolves it then.
		if obj.pruned || obj.prebuilt.choice == prebuiltPull {
			continue
		}
		if obj.BuildType() != BuildTypeDef && (bg.update || !obj.IsInstalled()) {
			dependents = append(dependents, obj)
		}
	}
	if len(dependents) == 0 {
		return nil
	}

	base, err := ResolveBase(ctx)
	if err != nil {
		return err
	}
	for _, obj := range dependents {
		obj.spec.Base = base
	}
	return nil
}

// Run executes the build graph
// First runs local builds, then submits scheduler jobs
func (bg *BuildGraph) Run(ctx context.Context) error {
	if err := refuseUnrunnable(ctx); err != nil {
		return err
	}
	if err := bg.resolveBase(ctx); err != nil {
		return err
	}
	if err := bg.runLocalStep(ctx); err != nil {
		return err
	}
	if err := bg.runSchedulerStep(); err != nil {
		return err
	}

	// Check if any apptainer jobs were run
	hasDefBuilds := false
	for _, obj := range bg.schedulerBuilds {
		if obj.BuildType() == BuildTypeDef {
			hasDefBuilds = true
			break
		}
	}
	if !hasDefBuilds {
		for _, obj := range bg.localBuilds {
			if obj.BuildType() == BuildTypeDef {
				hasDefBuilds = true
				break
			}
		}
	}

	if hasDefBuilds {
		logging.FromContext(ctx).Debug("apptainer was used; run 'apptainer cache clean' to free up space")
	}

	return nil
}

// installedAlready reports whether a build has nothing to do because its name is
// installed. A store build is filed beside the installed name, so it never has.
func (bg *BuildGraph) installedAlready(obj *BuildObject) bool {
	return !bg.update && !obj.StoreOverflow() && obj.IsInstalled()
}

// runLocalStep executes builds that don't require scheduler
func (bg *BuildGraph) runLocalStep(ctx context.Context) error {
	for _, obj := range bg.localBuilds {
		if bg.installedAlready(obj) {
			continue
		}
		usage.Worked()
		logging.FromContext(ctx).Debug("processing overlay (local build)", "name", obj.NameVersion())
		if err := obj.Build(ctx, len(obj.prunedDeps) > 0); err != nil {
			return fmt.Errorf("%s: %w", obj.Label(), err)
		}
	}
	return nil
}

// runSchedulerStep submits the builds that require the scheduler, as one graph.
//   - Every build takes its lock before the first one is submitted, so one that is held elsewhere leaves none queued.
//   - The first refused submission ends the graph. The jobs submitted before it stay.
func (bg *BuildGraph) runSchedulerStep() error {
	if bg.scheduler == nil {
		return nil
	}
	log := logging.FromContext(bg.ctx)

	var graph model.Graph
	jobs := make(map[string]*buildJob)
	defer func() {
		for _, job := range jobs {
			job.drop()
		}
	}()
	for _, obj := range bg.schedulerBuilds {
		if bg.installedAlready(obj) {
			continue
		}
		name := obj.NameVersion()
		// Another graph's job builds it, so this one waits for that job.
		if id := obj.submittedJob(); id != "" {
			bg.jobIDs[name] = id
			continue
		}
		log.Debug("processing overlay (scheduler job)", "name", name)

		node := model.Node{Name: name}
		for _, rawDep := range obj.Dependencies() {
			dep := bg.nodeName(rawDep)
			// Absent from the graph means the resolver satisfied it with an
			// installed version, so there is no job to wait on.
			depObj, inGraph := bg.graph[dep]
			if !inGraph {
				continue
			}
			if id, submitted := bg.jobIDs[dep]; submitted {
				node.AfterJobs = append(node.AfterJobs, id)
			} else if jobs[dep] != nil {
				node.After = append(node.After, dep)
			} else if !depObj.IsInstalled() {
				return fmt.Errorf("dependency %s for %s is not installed and was not submitted via scheduler", dep, name)
			}
		}

		job, err := bg.prepareJob(obj)
		if err != nil {
			return fmt.Errorf("failed to submit job for %s: %w", name, err)
		}
		jobs[name] = job
		node.Script = func() (string, error) { return bg.writeJobScript(job) }
		graph.Jobs = append(graph.Jobs, node)
	}

	return model.SubmitGraph(bg.ctx, bg.scheduler, graph, func(node model.Node, id model.JobID, err error) error {
		if errors.Is(err, model.ErrJobIDUnknown) {
			return fmt.Errorf("%s: %w", node.Name, err)
		}
		if err != nil {
			return fmt.Errorf("failed to submit job for %s: %w", node.Name, err)
		}
		logs := jobs[node.Name].log
		jobs[node.Name].submitted(id.String())
		delete(jobs, node.Name)
		bg.jobIDs[node.Name] = id.String()
		log.Info(fmt.Sprintf("Submitted %s as %s job %s", node.Name, bg.scheduler.Kind().Type, id))
		log.Info("  Log: " + logs)
		return nil
	})
}

// buildJob is a build that holds its lock until its job is submitted or it is dropped.
type buildJob struct {
	obj  *BuildObject
	lock BuildLockInfo
	log  string    // where the job logs, once its script is written
	hold io.Closer // letting go hands the lock to the job, which the scheduler then answers for
}

// submitted writes the ID of the job into the lock and lets go of it.
func (j *buildJob) submitted(id string) {
	j.lock.JobID = id
	_ = overwriteBuildLockFile(j.obj.LockPath(), j.lock) // best-effort; the lock is held
	submittedJobs.Store(j.obj.tgt.Lock, id)
	j.obj.Cleanup(false) //nolint:errcheck
	j.hold.Close()       //nolint:errcheck
}

// drop gives up the lock of a build that no job was submitted for.
func (j *buildJob) drop() {
	os.Remove(j.obj.LockPath()) //nolint:errcheck
	j.obj.Cleanup(true)         //nolint:errcheck
	j.hold.Close()              //nolint:errcheck
}

// prepareJob takes the lock of a build, provisioning micromamba first when the
// build needs it. The lock has no job ID yet.
func (bg *BuildGraph) prepareJob(obj *BuildObject) (*buildJob, error) {
	// The job runs the build on a compute node, which may have no outbound
	// access, so the toolchain is provisioned here on the submitting host.
	if obj.BuildType() != BuildTypeDef {
		if err := ensureMicromamba(bg.ctx); err != nil {
			return nil, err
		}
	}

	job := &buildJob{obj: obj, lock: BuildLockInfo{
		Runner:    string(bg.scheduler.Kind().Type), // e.g. "slurm", "pbs", "lsf", "htcondor"
		Node:      hostname(),
		PID:       os.Getpid(),
		CreatedAt: time.Now().Format(time.RFC3339),
	}}
	if err := obj.clearStaleLock(bg.ctx); err != nil {
		return nil, err
	}
	hold, err := acquireBuildLockFile(obj.LockPath(), job.lock)
	if err != nil {
		if os.IsExist(err) {
			return nil, fmt.Errorf("build already queued or running for %s (lock exists at %s)",
				obj.NameVersion(), obj.LockPath())
		}
		return nil, fmt.Errorf("failed to create build lock for %s: %w", obj.NameVersion(), err)
	}
	job.hold = hold
	if err := obj.adoptWorkspace(job.lock); err != nil {
		job.drop()
		return nil, err
	}
	return job, nil
}

// writeJobScript writes the job script of a build and returns its path.
func (bg *BuildGraph) writeJobScript(job *buildJob) (string, error) {
	obj := job.obj
	// Get script specs; when build.always_submit forces submission without directives, synthesize empty specs
	specs := obj.ScriptSpecs()
	if specs == nil {
		effRS := EffectiveResourceSpec(nil)
		specs = &model.ScriptSpecs{Spec: effRS}
	}
	useSubmitDir(specs)
	if scheduler.ProxyPerJob(scheduler.ProxyCreate) {
		specs.ProxyVia = jobscript.LoginNode()
	}

	SetJobName(specs, obj.NameVersion())
	SetJobTarget(specs)
	if err := ApplyShellSettings(bg.scheduler.Kind(), specs); err != nil {
		return "", err
	}

	// Create job specification
	jobSpec := &model.JobSpec{
		Name:           obj.NameVersion(),
		Command:        buildSchedulerCreateCommand(obj.jobTarget(), bg.jobFlagsFor(obj), bg.update, obj.StoreOverflow(), config.Global.SkipPrebuilt || obj.prebuilt.choice == prebuiltNone, obj.jobInput(bg.ctx)),
		Specs:          specs,
		OverrideOutput: true,
		Metadata: []model.HeaderRow{
			{Name: "Target", Value: obj.NameVersion()},
			{Name: "Build Type", Value: obj.BuildType().String()},
		},
	}
	script, err := scheduler.WriteNewJobScript(bg.scheduler.Kind(), jobSpec, LogsDir())
	if err != nil {
		return "", fmt.Errorf("failed to create batch script: %w", err)
	}
	job.log = specs.Control.AbsStdout()
	return script, nil
}

// useSubmitDir starts the job in the directory it was submitted from, unless the recipe names one.
// A foreground build and a submitted one then start in the same place, whichever scheduler runs the job: PBS otherwise starts a job in $HOME.
func useSubmitDir(specs *model.ScriptSpecs) {
	if specs.Control.WorkDir != "" {
		return
	}
	if cwd, err := os.Getwd(); err == nil {
		specs.Control.WorkDir = cwd
	}
}

// buildSchedulerCreateCommand returns the condatainer create command for a
// scheduler job, naming the build by target (a catalog name, or the arguments of
// an external script), and propagating flags, --update, --store and --no-prebuilt and
// ending with input, the heredoc jobInput writes, so the node needs no TTY.
func buildSchedulerCreateCommand(target, flags []string, update, store, noPrebuilt bool, input string) string {
	var cmd strings.Builder
	cmd.WriteString(utils.SelfCommand())
	cmd.WriteString(" create")
	for _, flag := range flags {
		cmd.WriteString(" ")
		cmd.WriteString(utils.ShellWord(flag))
	}
	if update {
		cmd.WriteString(" --update")
	}
	if store {
		cmd.WriteString(" --store")
	}
	if noPrebuilt {
		cmd.WriteString(" --no-prebuilt")
	}
	for _, token := range target {
		cmd.WriteString(" ")
		cmd.WriteString(utils.ShellWord(token))
	}
	cmd.WriteString(input)
	return cmd.String()
}

// PlannedStep is one node of a plan, as a caller reports it.
type PlannedStep struct {
	Name string
	Type artifact.Type
	// Arch is the architecture the plan is for, or noarch for a recipe that
	// runs anywhere.
	Arch      string
	Installed bool // already installed and used as is
	Pull      bool // a published copy will be pulled
	// Endpoint, Digest and Identity describe the copy a pull takes.
	Endpoint string
	Digest   string
	Identity meta.KeyRef
	// Equiv is the recipe's equivalence key, empty until planning can derive it.
	Equiv     meta.KeyRef
	InJob     bool     // built by a scheduler job
	DependsOn []string // nodes of this plan that must exist first
	// Deps are every #DEP: of the recipe as its key counts them, empty until
	// planning can derive the key.
	Deps          []PlannedDep
	RequiresInput bool // the recipe asks questions before it builds
	// Inputs are the inputs --input replaced the source of.
	Inputs []PlannedInput
	Path   string // where the overlay lands
	// Registry is where a published copy was looked for. It is empty when no
	// lookup applies, and NoRegistry says why.
	Registry   string
	NoRegistry string
	// Unreachable says the lookup could not reach the registry, so a copy that
	// was not found may still be there.
	Unreachable bool
}

// PlannedInput is an input whose source --input named. A link is never held, only its host.
type PlannedInput struct {
	Name string
	File bool   // the source is a file, not a link
	Host string // the host of a link
}

// PlannedDep is one dependency of a planned step, as the step's key counts it.
type PlannedDep struct {
	Name string
	Type artifact.Type
	// Role is how it enters the key: data by its equivalence, app by its name,
	// history not at all.
	Role      string
	Installed bool
	Path      string // where the installed one is
	Identity  meta.KeyRef
	Equiv     meta.KeyRef
}

// Plan returns the planned nodes in dependency order, planned for the
// architecture ctx carried into NewBuildGraph.
func (bg *BuildGraph) Plan() []PlannedStep {
	inJob := make(map[*BuildObject]bool, len(bg.schedulerBuilds))
	for _, obj := range bg.schedulerBuilds {
		inJob[obj] = true
	}
	steps := make([]PlannedStep, 0, len(bg.order))
	for _, obj := range bg.order {
		step := obj.PlannedStep(bg.ctx)
		step.InJob = inJob[obj]
		step.DependsOn = bg.graphDependencies(obj)
		if obj.prebuilt.choice == prebuiltPull {
			cand := obj.prebuilt.candidate
			step.Pull = true
			step.Endpoint = cand.endpoint
			step.Digest = cand.desc.Digest.String()
			step.Identity = registry.Identity(cand.annotations)
		}
		steps = append(steps, step)
	}
	return steps
}

// PlannedStep describes this object as a step planned for ctx's architecture,
// as built by itself: what a graph adds, a pull, a job or dependencies, is left
// out.
func (b *BuildObject) PlannedStep(ctx context.Context) PlannedStep {
	step := PlannedStep{
		Name:          b.NameVersion(),
		Type:          b.spec.Image.Type,
		Arch:          planArch(ctx),
		Installed:     !b.update && !b.storeOverflow && b.IsInstalled(),
		Equiv:         b.plannedEquiv,
		RequiresInput: b.spec.Source.RequiresInput,
		Path:          b.tgt.Path,
	}
	if b.spec.Image.Noarch {
		step.Arch = meta.ArchNone
	}
	for _, o := range b.overridesFor(ctx) {
		in := PlannedInput{Name: o.Name, File: !isLink(o.Value)}
		if !in.File {
			in.Host = hostOf(o.Value)
		}
		step.Inputs = append(step.Inputs, in)
	}
	if step.NoRegistry = b.noPrebuiltReason(ctx); step.NoRegistry == "" {
		step.Registry = b.catalogSource.Desc.OCI.Registry
		step.Unreachable = b.prebuilt.miss == missUnavailable
	}
	for _, edge := range b.plannedEdges {
		path := b.plannedDepPaths[edge.Name]
		step.Deps = append(step.Deps, PlannedDep{
			Name: edge.Name, Type: edge.Type, Role: edge.Role,
			Installed: path != "", Path: path,
			Identity: edge.Identity, Equiv: edge.Equiv,
		})
	}
	return step
}

// GetJobIDs returns the map of job IDs for scheduler builds
func (bg *BuildGraph) GetJobIDs() map[string]string {
	return bg.jobIDs
}
