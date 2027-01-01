// Package build turns resolved recipes into overlay images: Conda, script and
// Apptainer definition builds, their dependency graph and scheduler submission.
package build

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image/producer"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/runtime/apptainer"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/jobrequest"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
)

// ErrBuildDirExists reports a build workspace directory that is already there.
var ErrBuildDirExists = errors.New("build directory already exists")

// ErrNoRecipe reports a name only a recipe can have, which no source holds.
var ErrNoRecipe = errors.New("no source has a recipe of this name")

// ErrBuildCancelled reports a build the user interrupted. It is a context.Canceled, which a command exits on without printing.
var ErrBuildCancelled = fmt.Errorf("build cancelled by user: %w", context.Canceled)

// BuildType is how a target is built — the shape of its source, nothing more.
// What the payload *is* (os, app, data, env) is its artifact.Type.
//
// It is meta.BuildType, the type the manifest records. The unset value is "",
// which SourceSpec.BuildType returns until a source is resolved. There is no
// constant for meta.BuildTypeSnapshot: a freeze packs an overlay, it does not
// build one.
type BuildType = meta.BuildType

// Predefined build types.
const (
	BuildTypeConda  = meta.BuildTypeConda  // micromamba
	BuildTypeDef    = meta.BuildTypeDef    // apptainer definition file
	BuildTypeScript = meta.BuildTypeScript // recipe run as a shell script
)

// ScriptSpecs mirrors the scheduler module's job spec metadata.
type ScriptSpecs = model.ScriptSpecs

// BuildObject holds all state and implements all build operations.
type BuildObject struct {
	buildSource string
	// fromFile is a script or definition the user gave as a file. Its #DEP: are its own, and its name is not one the sources answer.
	fromFile bool
	// packages are the specs of a Conda build of several packages, each as typed.
	packages []string
	// submitJob is whether the build may go to the scheduler. A job re-runs
	// `create`, so a build has it only when the command can be reproduced: a
	// catalog name, or the file and target of an external build (SetJobArgs).
	submitJob bool
	// jobArgs are the create arguments that reproduce this build when it is not
	// named by the catalog.
	jobArgs    []string
	tempSource bool // Whether buildSource is a temp file this object writes
	// catalogRecipe is the recipe a catalog build runs. It is written to buildSource when the build takes its lock.
	catalogRecipe *recipe.Recipe
	// resources are the recipe's #NCPU:, #MEM:, #TIME: and #GPU:, as the recipe reader decoded them.
	resources jobrequest.Resources
	update    bool // If true, rebuild even if overlay already exists (atomic .new swap)
	// storeOverflow files the finished build under its identity instead of the
	// bare name, so a second build of a name is kept beside the first rather
	// than skipped. Set per object: it is what the user asked to build, never
	// its dependencies, which stay ordinary and are skipped when installed.
	storeOverflow bool
	// locked marks a rebuild described by a project lock rather than the
	// catalog: dependencies are mounted at supplied paths, the upstream digest
	// is the recorded one, and the output belongs to the caller.
	locked bool
	// label is what messages call a locked build, empty for any other.
	label string
	// lockedKeys are the keys the lock recorded. Only their schemes are used —
	// a rebuild derives with those rather than with the current pair, so a
	// scheme that shipped since does not make the result incomparable.
	lockedKeys      meta.Keys
	scriptSpecs     *model.ScriptSpecs
	condaChannelPkg string // channel-annotated package spec, e.g. "bioconda::star"; set when input uses "::" notation
	// description is the one the user gave with WithDescription. It replaces any
	// description the source declares.
	description string

	// Every question the build puts to the user and the answers, same order: one
	// per asked #INPUT:, consumed by the fetch. None is in Spec, so none can
	// enter the manifest.
	inputPrompts []string
	// inputNames are the names of the inputs inputPrompts ask for, in the same order.
	inputNames   []string
	inputAnswers []string

	// inputFiles is the file name each fetched #INPUT: was saved under, by input name.
	inputFiles map[string]string

	// tests are the recipe's #TEST: commands, placeholders filled, run in order after the script.
	tests []string

	// Placeholder values for a template recipe, e.g. {"star_version": "2.7.11b"}.
	// Handed to the catalog, which expands the recipe before it is written out.
	vars map[string]string
	// catalogSource is the exact collection whose recipe was selected. Its
	// descriptor supplies the registry prebuilts come from; local and Conda builds
	// leave it nil.
	catalogSource *catalog.Source
	// prebuilt is what planning decided about a published artifact for this node.
	prebuilt prebuiltPlan
	// plannedEquiv is the equivalence key this node will carry, derived while
	// planning so a dependent can be decided before this one is installed.
	plannedEquiv meta.KeyRef
	// plannedDeps is what dependencies not yet installed contribute to this
	// node's equivalence, by the name the dependency was requested under.
	plannedDeps map[string]plannedDep
	// plannedEdges are the dependency edges plannedEquiv was derived from, and
	// plannedDepPaths where each installed one is, by its name.
	plannedEdges    []meta.Dependency
	plannedDepPaths map[string]string
	// prunedDeps are the dependencies a planned pull leaves out of the plan.
	prunedDeps []string
	// pruned marks a node the plan dropped because only pulled nodes needed it.
	pruned bool

	// Build type and conda-specific fields
	buildType      BuildType
	packageName    string // conda: primary package name
	packageVersion string // conda: primary package version

	// What this build produces, and the only source for the name and type: the
	// manifest and the build environment both read them here.
	spec Spec

	// Where the work happens. Derived as one set by workspaceFor, so re-siting
	// it cannot move some paths and leave others behind. Removed after the build.
	ws Workspace

	// Where the image lands. Prepared is filled in once the build lock is held,
	// since it derives from the lock owner.
	tgt Target

	// lockHold is held while a local build owns its lock, or nil.
	lockHold *utils.FileLock

	// embedded are the rebuild sources staged into /.cnt verbatim beside the two
	// metadata documents: a recipe at resolution or a Conda build's exports once
	// the environment exists.
	embedded []embeddedFile

	// What the build learned once its sources and dependencies were known.
	keys         meta.Keys
	dependencies []meta.Dependency
	// depOverlays is the image of each dependency, in their order, "" for one not
	// installed. The recipe runs with these, and depImagePaths holds them by the
	// name each recorded edge has.
	depOverlays        []string
	depImagePaths      map[string]string
	provenanceComplete *bool
	buildTools         meta.BuildTools
	// apptainerBin is the apptainer the build's container step ran under, kept for the tools it records.
	apptainerBin apptainer.Bin

	// foreignRoot is set only by FromForeignRoot: a .sif or sandbox directory
	// condatainer did not build, packed by buildForeign instead of buildDef.
	foreignRoot *foreignRoot
}

// embeddedFile is one rebuild source staged into /.cnt and named by
// manifest.source.files.
type embeddedFile struct {
	SourceFile
	isSource bool
}

// embedSource records a file the image was built from.
func (b *BuildObject) embedSource(file SourceFile) {
	b.embed(embeddedFile{SourceFile: file, isSource: true})
}

// embed stages a file into /.cnt, replacing any earlier one of the same name so
// a re-resolved build does not stage two.
func (b *BuildObject) embed(file embeddedFile) {
	for i, have := range b.embedded {
		if have.Name == file.Name {
			b.embedded[i] = file
			return
		}
	}
	b.embedded = append(b.embedded, file)
}

// Spec returns the resolved description of the image this build produces.
func (b *BuildObject) Spec() Spec { return b.spec }

// Manifest returns what this build's image records about itself, including the
// sources it embeds — which are known only once they have been captured.
func (b *BuildObject) Manifest() meta.Manifest {
	m := b.spec.Manifest()
	for _, file := range b.embedded {
		if file.isSource {
			m.Source.Files = append(m.Source.Files, file.Name)
		}
	}
	m.Keys = b.keys
	m.Dependencies = b.dependencies
	m.ProvenanceComplete = b.provenanceComplete
	m.Build.Tools = b.buildTools
	return m
}

// Runtime returns the mount-time contract this build embeds in its image.
func (b *BuildObject) Runtime() meta.Runtime { return b.spec.Runtime() }

// Common interface implementations for BuildObject

func (b *BuildObject) NameVersion() string       { return b.spec.Image.Name }
func (b *BuildObject) BuildSource() string       { return b.buildSource }
func (b *BuildObject) Dependencies() []string    { return b.spec.Dependencies }
func (b *BuildObject) TmpDir() string            { return b.ws.Root }
func (b *BuildObject) TargetOverlayPath() string { return b.tgt.Path }
func (b *BuildObject) CntDirPath() string        { return b.ws.CntDir }
func (b *BuildObject) ScriptSpecs() *ScriptSpecs { return b.scriptSpecs }
func (b *BuildObject) Update() bool              { return b.update }

// SetStoreOverflow files this build under its identity rather than the bare
// name. See the storeOverflow field.
func (b *BuildObject) SetStoreOverflow(v bool) { b.storeOverflow = v }

// SetJobArgs makes an external script or definition file submittable: args are the
// create arguments that rebuild it, such as --name n --file f, and replace the name
// a catalog build is re-run by. A scheme:// source, an import and a Conda build stay local.
func (b *BuildObject) SetJobArgs(args []string) {
	defFile := b.buildType == BuildTypeDef && b.foreignRoot == nil && !strings.Contains(b.buildSource, "://")
	if (b.buildType != BuildTypeScript && !defFile) || len(args) == 0 {
		return
	}
	b.jobArgs, b.submitJob = args, scheduler.Enabled()
}

// jobTarget is what a submitted create command names the build by, and the
// description it was given.
func (b *BuildObject) jobTarget() []string {
	name := b.spec.Image.Name
	if channel, _, ok := strings.Cut(b.condaChannelPkg, "::"); ok {
		name = channel + "::" + name
	}
	target := []string{name}
	if len(b.jobArgs) > 0 {
		target = slices.Clone(b.jobArgs)
	}
	if b.description != "" {
		target = append(target, "--desc", b.description)
	}
	return target
}

// SetDescription gives the build a description of the user's, over the one its
// Conda package or source declares.
func (b *BuildObject) SetDescription(description string) {
	b.description = description
	b.overrideDescription()
}

// StoreOverflow reports whether this build is filed by identity.
func (b *BuildObject) StoreOverflow() bool    { return b.storeOverflow }
func (b *BuildObject) BuildType() BuildType   { return b.buildType }
func (b *BuildObject) InputAnswers() []string { return b.inputAnswers }

func (b *BuildObject) String() string {
	return fmt.Sprintf(`BuildObject:
		name_version: %s
		build_source_type: %s
		build_source: %s
		dependencies: %v
		script_specs: %v
		target_overlay_path: %s
		cnt_dir_path: %s`,
		b.spec.Image.Name, b.buildType, b.buildSource,
		b.spec.Dependencies, b.scriptSpecs,
		b.tgt.Path, b.ws.CntDir,
	)
}

// Build runs the build, reporting a cancellation once.
//   - A build whose ctx is cancelled returns ErrBuildCancelled, whichever step it failed in.
func (b *BuildObject) Build(ctx context.Context, buildDeps bool) error {
	ctx, stop := watchCancel(ctx, b.spec.Image.Name)
	err := b.dispatch(ctx, buildDeps)
	if err != nil && ctx.Err() != nil && !errors.Is(err, ErrBuildCancelled) {
		err = fmt.Errorf("%w: %w", ErrBuildCancelled, err)
	}
	stop(err)
	return err
}

// dispatch runs the build implementation for buildType.
func (b *BuildObject) dispatch(ctx context.Context, buildDeps bool) error {
	switch b.buildType {
	case BuildTypeConda:
		return b.buildConda(ctx)
	case BuildTypeDef:
		if b.foreignRoot != nil {
			return b.buildForeign(ctx)
		}
		return b.buildDef(ctx)
	default: // BuildTypeScript
		return b.buildScript(ctx, buildDeps)
	}
}

// setupCondaFields parses packageName and packageVersion from nameVersion/buildSource.
// Must be called before setting buildType = BuildTypeConda.
func (b *BuildObject) setupCondaFields() error {
	parts := strings.Split(b.spec.Image.Name, "/")
	if b.buildSource != "" || len(b.packages) > 0 {
		// A file or a package list: name without version is OK.
		if len(parts) == 2 {
			b.packageName = parts[0]
			b.packageVersion = parts[1]
		} else {
			b.packageName = b.spec.Image.Name
			b.packageVersion = "env"
		}
	} else {
		// Standard conda package: must be name/version.
		if len(parts) != 2 {
			if b.condaChannelPkg != "" {
				return fmt.Errorf("channel-annotated package requires a version (e.g. %s=1.0)", b.condaChannelPkg)
			}
			if len(parts) > 2 {
				return ErrNoRecipe
			}
			return errors.New("conda package must be in format name/version")
		}
		b.packageName = parts[0]
		b.packageVersion = parts[1]
		if b.condaChannelPkg != "" {
			b.packageName = b.condaChannelPkg
		}
	}
	return nil
}

// setCondaSpec fills the Spec for a Conda build. A Conda environment carries its
// own libraries, so it is always an app contributing only its prefix — there is
// no recipe to take #ENV: from. A Conda file's #DESC: is the description.
func (b *BuildObject) setCondaSpec() {
	b.spec.Image.Type = artifact.TypeApp
	b.spec.Image.Prefix = meta.Prefix(b.spec.Image.Name, artifact.TypeApp)
	b.spec.Image.Env = nil
	b.spec.Image.Description = ""
	defer b.overrideDescription()

	src := &CondaSource{Channels: conda.WithoutLogins(conda.Channels())}
	switch {
	case b.buildSource != "" && utils.IsCondaFile(b.buildSource):
		data, err := os.ReadFile(b.buildSource)
		if err != nil {
			// The file is read again at execution; a failure here only costs
			// the captured copy, so resolution does not fail on it.
			slog.Default().Debug("could not capture conda input file", "path", b.buildSource, "err", err)
		}
		src.File = &SourceFile{Name: filepath.Base(b.buildSource), Data: data}
		b.spec.Image.Description = descOf(data)
	case len(b.packages) > 0:
		src.Packages = slices.Clone(b.packages)
	default:
		src.Package = &CondaPackage{
			Name:           b.packageName,
			Version:        b.packageVersion,
			ChannelPackage: b.condaChannelPkg,
		}
	}
	b.spec.Source = SourceSpec{Conda: src}
}

// RequiresScheduler reports whether this build goes to the scheduler: submission
// is enabled and the recipe carries directives, or its kind is one
// build.always_submit names.
func (b *BuildObject) RequiresScheduler() bool {
	return b.submitJob && b.asksForJob()
}

// asksForJob reports whether the script or the image type asks for a job, whether or not one can be submitted.
func (b *BuildObject) asksForJob() bool {
	return model.HasSchedulerSpecs(b.scriptSpecs) || AlwaysSubmit(b.spec.Image.Type)
}

// BuildLockInfo holds metadata stored inside a build lock file.
type BuildLockInfo = producer.Info

// LockPath returns the lock file path.
func (b *BuildObject) LockPath() string { return b.tgt.Lock }

// writeBuildLock creates the lock file, holds it and writes JSON metadata.
// Returns an os.ErrExist-wrapped error if the lock already exists.
func (b *BuildObject) writeBuildLock(info BuildLockInfo) error {
	hold, err := acquireBuildLockFile(b.tgt.Lock, info)
	if err == nil {
		b.lockHold = hold
	}
	return err
}

// readBuildLock reads and parses the lock file JSON.
// An empty or corrupt file (old empty-lock format) returns a zero-value struct.
func (b *BuildObject) readBuildLock() (BuildLockInfo, error) {
	return readBuildLockFile(b.tgt.Lock)
}

// updateBuildLock overwrites the lock file contents.
func (b *BuildObject) updateBuildLock(info BuildLockInfo) error {
	return overwriteBuildLockFile(b.tgt.Lock, info)
}

// submittedJobs maps a lock file to the job this process submitted for it.
var submittedJobs sync.Map

// submittedJob is the job this process submitted that holds b's lock, or "".
func (b *BuildObject) submittedJob() string {
	id, ok := submittedJobs.Load(b.tgt.Lock)
	if !ok {
		return ""
	}
	if info, err := b.readBuildLock(); err != nil || info.JobID != id {
		return ""
	}
	return id.(string)
}

// abandonedLock returns the owner of a build lock that is gone, or nil. It changes nothing.
//   - A live owner is an error. So is one that cannot be checked, and the error says why.
//   - This job's own lock is not abandoned: createBuildLock adopts it. Neither is a job this process submitted, which a plan waits for.
//   - A lock that cannot be read and that nothing holds has a zero owner.
func (b *BuildObject) abandonedLock() (*BuildLockInfo, error) {
	if !utils.FileExists(b.tgt.Lock) {
		return nil, nil
	}
	name := b.spec.Image.Name

	info, readErr := b.readBuildLock()
	if readErr != nil {
		if stale, _, _ := isBuildLockStale(b.tgt.Lock, BuildLockInfo{}); !stale {
			return nil, fmt.Errorf("build lock found for %s.\nLock file: %s", name, b.tgt.Lock)
		}
		return &BuildLockInfo{}, nil
	}
	if info.JobID != "" && info.JobID == scheduler.CurrentJobID() {
		return nil, nil
	}

	stale, jobStatus, checkErr := isBuildLockStale(b.tgt.Lock, info)
	if stale {
		return &info, nil
	}
	if info.JobID != "" && info.JobID == b.submittedJob() {
		return nil, nil
	}
	if checkErr != nil {
		return nil, fmt.Errorf("build lock found for %s: %w.\nLock file: %s", name, checkErr, b.tgt.Lock)
	}

	statusHint := ""
	switch jobStatus {
	case model.JobPending:
		statusHint = fmt.Sprintf(" (job %s is pending in queue)", info.JobID)
	case model.JobHeld:
		statusHint = fmt.Sprintf(" (job %s is held)", info.JobID)
	case model.JobSuspended:
		statusHint = fmt.Sprintf(" (job %s is suspended)", info.JobID)
	case model.JobRunning:
		if info.JobID != "" {
			statusHint = fmt.Sprintf(" (job %s is running)", info.JobID)
		} else if info.PID != 0 {
			statusHint = fmt.Sprintf(" (pid %d is running)", info.PID)
		}
	}
	return nil, fmt.Errorf("build lock found for %s%s.\nLock file: %s", name, statusHint, b.tgt.Lock)
}

// clearStaleLock removes an abandoned build lock, with the partial output and workspace its owner left.
//   - A live owner is an error.
//   - Runs in update mode too, which is how a user retries after a killed build.
func (b *BuildObject) clearStaleLock(ctx context.Context) error {
	info, err := b.abandonedLock()
	if err != nil || info == nil {
		return err
	}
	name := b.spec.Image.Name
	if removed, _ := producer.RemoveStale(b.tgt.Lock); !removed {
		return fmt.Errorf("build lock found for %s.\nLock file: %s", name, b.tgt.Lock)
	}
	if *info == (BuildLockInfo{}) {
		logging.FromContext(ctx).Warn("Corrupt build lock, removed", "name", name)
		return nil
	}
	detail := info.JobID
	if detail == "" {
		detail = fmt.Sprintf("pid=%d", info.PID)
	}
	logging.FromContext(ctx).Warn("Stale build lock, removed", "name", name, "detail", detail)
	b.removeOrphanedOutput(ctx, *info)
	b.removeOwnerWorkspace(*info)
	return nil
}

// createBuildLock starts a local build: it clears an abandoned lock, takes the lock and writes the recipe the build runs.
//   - With WithLockWait it first waits for a running holder. skip is then true when that holder installed the overlay.
func (b *BuildObject) createBuildLock(ctx context.Context) (skip bool, err error) {
	waited, err := b.takeBuildLock(ctx)
	if err != nil {
		return false, err
	}
	if waited {
		InvalidateInstalledOverlays()
		if skip, err := checkShouldBuild(b); skip || err != nil {
			b.removeBuildLock()
			return skip, err
		}
	}
	if err := b.writeSource(); err != nil {
		b.removeBuildLock()
		return false, err
	}
	return false, nil
}

// takeBuildLock clears an abandoned lock and claims a new one, and reports whether it waited for another holder.
func (b *BuildObject) takeBuildLock(ctx context.Context) (waited bool, err error) {
	wait := waitsForLock(ctx)
	// A holder that claims between the wait and the claim is waited for too, a few times over.
	for attempt := 0; ; attempt++ {
		if wait {
			w, err := producer.Await(ctx, b.tgt.Lock, b.spec.Image.Name)
			waited = waited || w
			if err != nil {
				return waited, err
			}
		}
		if err = b.clearStaleLock(ctx); err == nil {
			err = b.claimBuildLock()
		}
		if err == nil || !wait || attempt == 3 {
			return waited, err
		}
	}
}

type lockWaitKey struct{}

// WithLockWait makes a build under ctx wait while a running process holds its build lock, where it otherwise refuses.
func WithLockWait(ctx context.Context) context.Context {
	return context.WithValue(ctx, lockWaitKey{}, true)
}

func waitsForLock(ctx context.Context) bool {
	wait, _ := ctx.Value(lockWaitKey{}).(bool)
	return wait
}

// refuseBusyLock refuses a build whose lock another owner holds, unless the build waits for it.
func (b *BuildObject) refuseBusyLock(ctx context.Context) error {
	if waitsForLock(ctx) {
		return nil
	}
	_, err := b.abandonedLock()
	return err
}

// writeSource writes a catalog build's recipe into its workspace. A build from a file or a lock has its source already.
func (b *BuildObject) writeSource() error {
	if b.catalogRecipe == nil {
		return nil
	}
	path, err := writeRecipeFile(b.catalogRecipe, b.ws.Source)
	if err != nil {
		return err
	}
	b.buildSource = path
	return nil
}

// claimBuildLock creates the lock file for a local build.
// If a scheduler job lock already exists for this job, it adopts that lock
// (updating it with the runtime node and PID) instead of failing.
func (b *BuildObject) claimBuildLock() error {
	info := BuildLockInfo{
		Runner:    "local",
		Node:      hostname(),
		PID:       os.Getpid(),
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	if err := b.writeBuildLock(info); err != nil {
		if !os.IsExist(err) {
			return fmt.Errorf("failed to create build lock: %w", err)
		}
		// Lock exists — check if it belongs to our scheduler job.
		existing, readErr := b.readBuildLock()
		if readErr == nil && existing.Runner != "local" && existing.Runner != "" {
			if myJobID := scheduler.CurrentJobID(); myJobID != "" && existing.JobID == myJobID {
				// Adopt the lock: update with runtime node + PID.
				existing.Node = hostname()
				existing.PID = os.Getpid()
				if err := b.updateBuildLock(existing); err != nil {
					return err
				}
				b.setPreparedPath(existing)
				if err := b.adoptWorkspace(existing); err != nil {
					b.removeBuildLock()
					return err
				}
				return nil
			}
		}
		return fmt.Errorf("build already in progress: lock file exists at %s", b.tgt.Lock)
	}
	b.setPreparedPath(info)
	if err := b.adoptWorkspace(info); err != nil {
		b.removeBuildLock()
		return err
	}
	return nil
}

// adoptWorkspace re-sites all temporary build state under the identity in the
// lock, moving what the workspace already holds. Local builds normally already
// use this path; scheduler jobs adopt the scheduler-job workspace.
func (b *BuildObject) adoptWorkspace(info BuildLockInfo) error {
	next := workspaceForOwner(b.spec.Image.Name, b.ws.BaseRoot, b.ws.isDef, info)
	if next.Root == b.ws.Root {
		return nil
	}
	old := b.ws
	if utils.DirExists(old.Root) {
		if err := utils.MkdirAllShared(filepath.Dir(next.Root)); err != nil {
			return err
		}
		if err := os.Rename(old.Root, next.Root); err != nil {
			return fmt.Errorf("failed to adopt build workspace %s: %w", next.Root, err)
		}
	}
	b.ws = next
	if b.tempSource && b.buildSource == old.Source {
		b.buildSource = next.Source
	}
	return nil
}

func (b *BuildObject) removeOwnerWorkspace(info BuildLockInfo) {
	ws := workspaceForOwner(b.spec.Image.Name, b.ws.BaseRoot, b.ws.isDef, info)
	utils.RemoveAllWritable(ws.Root) //nolint:errcheck
	utils.RemoveDirIfEmpty(filepath.Dir(ws.Root))
}

// setPreparedPath records where this build writes its output, derived from the
// lock it actually holds. An adopted scheduler lock names the job, so the
// submitter and the job that runs it agree on the path.
func (b *BuildObject) setPreparedPath(info BuildLockInfo) {
	b.tgt.Prepared = preparedPathFor(b.tgt.Path, info)
}

// PreparedPath is where this build writes its output before installing it.
// Empty until the build lock is held.
func (b *BuildObject) PreparedPath() string { return b.tgt.Prepared }

// removeBuildLock removes the lock file on build completion or failure.
func (b *BuildObject) removeBuildLock() {
	os.Remove(b.tgt.Lock) //nolint:errcheck
	if b.lockHold != nil {
		b.lockHold.Close() //nolint:errcheck
		b.lockHold = nil
	}
}

// removeOrphanedOutput removes the partial output a dead lock owner left behind.
// The path is recomputed from the lock, which is why prepared paths derive from
// the owner: a build killed mid-write never cleans up after itself.
func (b *BuildObject) removeOrphanedOutput(ctx context.Context, info BuildLockInfo) {
	orphan := preparedPathFor(b.tgt.Path, info)
	if err := os.Remove(orphan); err == nil {
		logging.FromContext(ctx).Warn("Removed partial output from stale build", "path", orphan)
	}
}

// effectiveNcpus returns the effective total CPUs (CpusPerRank × RanksPerNode) for this build.
func (b *BuildObject) effectiveNcpus() int {
	rs := EffectiveResourceSpec(b.scriptSpecs)
	cpus := rs.CpusPerRank
	if rs.RanksPerNode > 1 {
		cpus *= rs.RanksPerNode
	}
	return cpus
}

// IsInstalled reports whether the file this build writes is there. A copy in another images directory does not count.
func (b *BuildObject) IsInstalled() bool {
	_, err := os.Stat(b.tgt.Path)
	return err == nil
}

// GetMissingDependencies lists the dependencies that are not installed, as written. An
// overlay path is satisfied by the file being there, a name by an installed
// release in its range.
func (b *BuildObject) GetMissingDependencies() ([]string, error) {
	have := InstalledVersions(nil)
	var missing []string
	for _, dep := range b.spec.Dependencies {
		// An overlay path is satisfied by the file being there. The installed map
		// is keyed by name, so a path would never match it and would look
		// permanently missing.
		if utils.IsOverlay(dep) || utils.IsSif(dep) {
			if !utils.FileExists(dep) {
				missing = append(missing, dep)
			}
			continue
		}
		parsed, err := module.ParseDep(dep)
		if err != nil {
			continue
		}
		if have.Newest(parsed) == "" {
			missing = append(missing, dep)
		}
	}
	return missing, nil
}

// CreateBuildDirs creates the host directories of a build.
//   - Layout: <buildDir>/cnt/ (bound as /cnt) and <buildDir>/tmp/ (bound as ScratchPath).
//   - A directory left by an earlier build is refused unless force removes it.
func (b *BuildObject) CreateBuildDirs(ctx context.Context, force bool) error {
	buildDir := b.ws.BuildDir
	if utils.DirExists(buildDir) {
		if !force {
			return fmt.Errorf("%w: %s", ErrBuildDirExists, buildDir)
		}
		os.RemoveAll(buildDir) //nolint:errcheck
	}

	if err := ensureWorkspaceRoot(b); err != nil {
		return err
	}
	if err := utils.MkdirAllShared(b.ws.CntDir); err != nil {
		return fmt.Errorf("failed to create build cnt dir %s: %w", b.ws.CntDir, err)
	}
	buildTmpDir := filepath.Join(buildDir, "tmp")
	if err := utils.MkdirAllShared(buildTmpDir); err != nil {
		return fmt.Errorf("failed to create build tmp dir: %w", err)
	}
	logging.FromContext(ctx).Debug("build directory created", "path", buildDir)
	return nil
}

// retargetWorkspace re-sites the build workspace when the recipe's type implies
// a different tmp root than the name shape did. A no-op unless the recipe
// declared #TYPE:, which is the only way the two disagree.
func (b *BuildObject) retargetWorkspace() {
	typ := b.spec.Image.Type
	root := tmpRootForType(typ)
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	b.ws = workspaceFor(b.spec.Image.Name, root, false)
}

// Cleanup removes the build workspace (materialized recipe, tmp overlay, build dir), plus the partial target overlay on failure.
//   - A workspace holding directories without owner write permission is made removable only if the plain removal fails.
func (b *BuildObject) Cleanup(failed bool) error {
	log := slog.Default()

	// Every generated input and intermediate belongs to this producer root.
	if b.ws.Root != "" {
		log.Debug("cleaning up build workspace", "path", b.ws.Root)
		if err := utils.RemoveAllWritable(b.ws.Root); err != nil && !os.IsNotExist(err) {
			log.Warn("Failed to remove build workspace", "path", b.ws.Root, "err", err)
		}
		utils.RemoveDirIfEmpty(filepath.Dir(b.ws.Root))
		utils.RemoveDirIfEmpty(b.ws.BaseRoot)
	}

	// On failure remove only this build's own output. The installed image is
	// never touched: a build writes to preparedPath and installs by rename, so
	// whatever is at targetOverlayPath is a complete image someone may be using.
	if failed && b.tgt.Prepared != "" {
		if err := os.Remove(b.tgt.Prepared); err != nil && !os.IsNotExist(err) {
			log.Warn("Failed to remove partial build output", "path", b.tgt.Prepared, "err", err)
		}
	}

	return nil
}

// parseScriptMetadata reads a script's or definition's dependencies, resources and questions, and asks the questions.
func (b *BuildObject) parseScriptMetadata(ctx context.Context) error {
	if b.buildSource == "" {
		return nil
	}
	if err := b.parseRecipeHeaders(ctx); err != nil {
		return err
	}
	if err := b.collectInputAnswers(ctx); err != nil {
		return err
	}
	return b.resolveResourceSpec()
}

// parseDefinitionMetadata is parseScriptMetadata for a definition. A scheme:// source has no file to read.
func (b *BuildObject) parseDefinitionMetadata(ctx context.Context) error {
	if strings.Contains(b.buildSource, "://") {
		return nil
	}
	return b.parseScriptMetadata(ctx)
}

// descOf is the value of the first #DESC: of text's header block, or "".
func descOf(text []byte) string {
	for _, a := range notation.Scan(text) {
		if a.Key == "#DESC" {
			return a.Value
		}
	}
	return ""
}

// parseRecipeHeaders reads the #DEP: lines, the asked #INPUT: prompts and the #TEST: commands from the build source.
// Skips parsing when the catalog already read the recipe, whose deps arrive expanded.
func (b *BuildObject) parseRecipeHeaders(ctx context.Context) error {
	if b.inputPrompts != nil || b.tempSource {
		return nil
	}
	file, err := os.Open(b.buildSource)
	if err != nil {
		return fmt.Errorf("failed to open %s: %w", b.buildSource, err)
	}
	defer file.Close()
	rec, err := recipe.Parse(b.buildSource, file)
	if err != nil {
		return fmt.Errorf("failed to parse inputs: %w", err)
	}
	if err := rec.CheckBuildable(); err != nil {
		return fmt.Errorf("%s: %w", b.buildSource, err)
	}
	b.setAsked(rec.Asked(planArch(ctx)))
	b.tests, b.resources = rec.Tests, rec.Resources
	if b.spec.Dependencies == nil {
		b.spec.Dependencies = rec.Deps
	}
	return nil
}

// setAsked records the questions of a recipe's asked inputs and the names they belong to.
func (b *BuildObject) setAsked(asked []recipe.Asked) {
	b.inputPrompts, b.inputNames = nil, nil
	for _, a := range asked {
		b.inputPrompts = append(b.inputPrompts, a.Prompt)
		b.inputNames = append(b.inputNames, a.Name)
	}
}

// promptsLeft are the questions no --input answers, in declaration order.
func (b *BuildObject) promptsLeft(ctx context.Context) []string {
	overrides := overridesOf(ctx)
	var left []string
	for i, prompt := range b.inputPrompts {
		if i < len(b.inputNames) {
			if _, ok := overrides[b.inputNames[i]]; ok {
				continue
			}
		}
		left = append(left, prompt)
	}
	return left
}

// collectInputAnswers asks for the questions the recipe declares that --input did not answer: each asked #INPUT:, in order.
//   - --yes has no answer to give, so a question left is refused here, before anything is planned.
func (b *BuildObject) collectInputAnswers(ctx context.Context) error {
	b.inputAnswers = []string{}
	prompts := b.promptsLeft(ctx)
	if len(prompts) == 0 || planOnly(ctx) {
		return nil
	}

	if utils.ShouldAnswerYes() {
		return fmt.Errorf("%s asks for a download link or the path of a file, and --yes gives none", b.spec.Image.Name)
	}

	// Prompts require a TTY or piped stdin (e.g. scheduler job with embedded heredoc)
	if !utils.IsInteractiveShell() && !utils.IsStdinPiped() {
		return fmt.Errorf("recipe for %s requires input, but no TTY is available", b.spec.Image.Name)
	}

	answers, err := AskInputs(ctx, b.spec.Image.Name, prompts)
	if err != nil {
		return err
	}
	b.inputAnswers = answers
	return nil
}

// resolveResourceSpec parses the resources the build script asks for and sets b.scriptSpecs.
//   - The script is read from one source, as a run script is: the current scheduler's directives, else the #KEY: resource headers, else another scheduler's directives.
//   - The resource headers come from the recipe reader, which has already refused every header a build recipe does not read, container and job-control headers included.
//
// Applies the priority chain: DefaultSpec() → script → current job resources.
func (b *BuildObject) resolveResourceSpec() error {
	name, specs, err := b.readScriptSpecs()
	if err != nil {
		return err
	}
	b.scriptSpecs = specs

	// Scheduler directives were found but resource parsing failed (unsupported flags).
	// Build cannot proceed without a normalized resource spec.
	if model.IsUnparsed(specs) {
		return fmt.Errorf("build script %s has scheduler directives that cannot be read: %w", name, specs.SpecErr)
	}

	// Resolve using the priority chain: DefaultSpec() → script → job resources.
	specs.Spec = EffectiveResourceSpec(specs)
	return nil
}

// readScriptSpecs reads the build script's resources, and returns the name messages call it by.
//   - A catalog recipe is read from memory, under its overlay name: its file is not written yet.
//   - Its specs name no script, so its job log points at no file.
func (b *BuildObject) readScriptSpecs() (string, *model.ScriptSpecs, error) {
	if b.catalogRecipe == nil {
		specs, err := scheduler.ReadScriptSpecsFor(b.buildSource, b.resources.Request(), jobrequest.Subjects{})
		return b.buildSource, specs, err
	}
	name := b.spec.Image.Name
	specs, err := scheduler.ReadScriptSpecsText(name, b.catalogRecipe.Script(), b.resources.Request(), jobrequest.Subjects{})
	if err != nil {
		return name, nil, err
	}
	specs.ScriptPath = ""
	return name, specs, nil
}

// NewBuildObject creates a BuildObject from a name/version string
// Format: "name/version" for conda/shell, "name" for def, "prefix/name/version" for ref
// All overlays are stored in imagesDir regardless of type
func NewBuildObject(ctx context.Context, nameVersion string, external bool, imagesDir string, update bool) (*BuildObject, error) {
	return newBuildObject(ctx, nameVersion, external, imagesDir, update, false)
}

// NewStoreBuildObject is NewBuildObject for a build filed by identity. It is
// resolved even when the bare name is installed, since a second build of that
// name is the point.
func NewStoreBuildObject(ctx context.Context, nameVersion string, imagesDir string, update bool) (*BuildObject, error) {
	return newBuildObject(ctx, nameVersion, false, imagesDir, update, true)
}

func newBuildObject(ctx context.Context, nameVersion string, external bool, imagesDir string, update, store bool) (*BuildObject, error) {
	normalized := module.Normalize(nameVersion)

	// Handle channel annotation (e.g. "bioconda::star/2.7.11b"):
	// strip the channel prefix for path/naming; keep it for the micromamba spec.
	var condaChannelPkg string
	if colonIdx := strings.Index(normalized, "::"); colonIdx != -1 {
		channel := normalized[:colonIdx]
		rest := normalized[colonIdx+2:] // "star/2.7.11b" or "star"
		pkgName := rest
		if before, _, ok := strings.Cut(rest, "/"); ok {
			pkgName = before
		}
		condaChannelPkg = channel + "::" + pkgName
		normalized = rest // strip channel prefix for sqf naming and env path
	}

	// Provisional type from the name shape. The recipe's entry is authoritative
	// and may override it via #TYPE:, but the workspace has to be sited before
	// anything is looked up — createConcreteType re-points it if the type moves.
	typ := recipe.DeriveType(normalized, "", false, "")

	// Use fast local storage for app builds; keep a stable path for data.
	// A definition build re-sites this in asDefinitionBuild once its type is known.
	tmpDir := tmpRootForType(typ)

	// Make tmpDir absolute
	if absDir, err := filepath.Abs(tmpDir); err == nil {
		tmpDir = absDir
	}

	// Create base object with resolved absolute path (including symlinks)
	targetOverlay := filepath.Join(imagesDir, strings.ReplaceAll(normalized, "/", "--")+".sqf")
	if abs, err := filepath.Abs(targetOverlay); err == nil {
		targetOverlay = abs
	}
	if real, err := filepath.EvalSymlinks(filepath.Dir(targetOverlay)); err == nil {
		targetOverlay = filepath.Join(real, filepath.Base(targetOverlay))
	}

	ws := workspaceFor(normalized, tmpDir, false)

	logging.FromContext(ctx).Debug("creating build object",
		"input", nameVersion, "nameVersion", normalized,
		"targetOverlay", targetOverlay, "cntDir", ws.CntDir)

	base := &BuildObject{
		spec:            Spec{Image: ImageSpec{Name: normalized, Type: typ}},
		ws:              ws,
		tgt:             targetFor(targetOverlay),
		submitJob:       scheduler.Enabled(),
		update:          update,
		storeOverflow:   store,
		condaChannelPkg: condaChannelPkg,
	}

	if external {
		// External builds don't need to resolve build source
		return createConcreteType(ctx, base, tmpDir)
	}

	// Already installed: skip resolving the concrete type. Not in update or store
	// mode, where the type has to be resolved to build.
	if !update && !store && base.IsInstalled() {
		base.buildType = BuildTypeScript
		return base, nil
	}

	if err := base.refuseBusyLock(ctx); err != nil {
		return nil, err
	}

	// Resolve build source and determine concrete type
	return createConcreteType(ctx, base, tmpDir)
}

// Option adjusts a BuildObject made from a source the user supplied.
type Option func(*sourceOptions)

type sourceOptions struct{ name, description string }

// WithName names the artifact, whatever the target path is called. It also
// overrides a script's #TARGET:.
func WithName(name string) Option {
	return func(o *sourceOptions) { o.name = module.Normalize(name) }
}

// WithDescription sets the artifact's description, over any #DESC: the source
// declares.
func WithDescription(description string) Option {
	return func(o *sourceOptions) { o.description = description }
}

// overrideDescription puts the user's description over the one a source gave.
func (b *BuildObject) overrideDescription() {
	if b.description != "" {
		b.spec.Image.Description = b.description
	}
}

func applyOptions(opts []Option) sourceOptions {
	var o sourceOptions
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// nameFor is the artifact name: the option's when one was given, else fallback.
func nameFor(fallback string, opts []Option) string {
	if o := applyOptions(opts); o.name != "" {
		return o.name
	}
	return fallback
}

// NewCondaObjectWithSource creates a Conda BuildObject packing one image from a
// YAML or spec file into imagesDir/<nameVersion>.sqf, a / in it written as --.
// With an empty file it installs the package nameVersion names. With WithName,
// nameVersion only spells the file, and the option is the artifact's name.
func NewCondaObjectWithSource(nameVersion, file, imagesDir string, update bool, opts ...Option) (*BuildObject, error) {
	return newCondaObject(nameVersion, file, nil, imagesDir, update, opts)
}

// NewCondaObjectWithPackages is NewCondaObjectWithSource for a list of package
// specs. A spec is passed whole, so a comma in one belongs to it.
func NewCondaObjectWithPackages(nameVersion string, packages []string, imagesDir string, update bool, opts ...Option) (*BuildObject, error) {
	return newCondaObject(nameVersion, "", packages, imagesDir, update, opts)
}

func newCondaObject(nameVersion, file string, packages []string, imagesDir string, update bool, opts []Option) (*BuildObject, error) {
	if file != "" {
		if err := checkSourcePath(file); err != nil {
			return nil, err
		}
	}
	normalized := module.Normalize(nameVersion)
	name, fileStem := normalized, strings.ReplaceAll(normalized, "/", "--")
	if o := applyOptions(opts); o.name != "" {
		name, fileStem = o.name, strings.ReplaceAll(nameVersion, "/", "--")
	}

	// A conda environment is an app, so it always gets fast local scratch.
	tmpDir := tmpRootForType(artifact.TypeApp)

	// Make tmpDir absolute
	if absDir, err := filepath.Abs(tmpDir); err == nil {
		tmpDir = absDir
	}

	targetOverlay := filepath.Join(imagesDir, fileStem+".sqf")
	if abs, err := filepath.Abs(targetOverlay); err == nil {
		targetOverlay = abs
	}

	ws := workspaceFor(name, tmpDir, false)

	slog.Default().Debug("creating conda build object",
		"nameVersion", nameVersion, "file", file, "packages", packages,
		"targetOverlay", targetOverlay, "cntDir", ws.CntDir)

	base := &BuildObject{
		spec:        Spec{Image: ImageSpec{Name: name, Type: artifact.TypeApp}},
		ws:          ws,
		tgt:         targetFor(targetOverlay),
		buildSource: file,
		packages:    slices.Clone(packages),
		update:      update,
		description: applyOptions(opts).description,
	}

	if err := base.setupCondaFields(); err != nil {
		return nil, err
	}
	base.buildType = BuildTypeConda
	base.setCondaSpec()
	if input := base.spec.Source.Conda.File; input != nil {
		if err := conda.CheckPip(input.Data); err != nil {
			return nil, err
		}
	}
	return base, nil
}

// Redistributable is the recipe's #REDISTRIBUTE: answer, or nil when it gave none.
func (b *BuildObject) Redistributable() *bool { return b.spec.Image.Redistribute }

// captureLocalSourceSpec fills the Spec from a local script or definition the
// user supplied rather than the catalog, parsed with the same reader so a recipe
// means the same either way. A parse failure only costs descriptive metadata.
func (b *BuildObject) captureLocalSourceSpec(isDef bool) {
	// Drop anything a previous source contributed; the recipe below re-supplies it.
	defer b.overrideDescription()
	b.spec.Image.Description = ""
	b.spec.Image.URL = ""
	b.spec.Image.License = ""
	b.spec.Image.Redistribute = nil
	b.spec.Image.Prefix = meta.Prefix(b.spec.Image.Name, b.spec.Image.Type)
	b.spec.Image.Env = nil

	data, err := os.ReadFile(b.buildSource)
	if err != nil {
		slog.Default().Debug("could not read build source for metadata", "path", b.buildSource, "err", err)
		return
	}
	file := SourceFile{Name: filepath.Base(b.buildSource), Data: data}
	if isDef {
		b.spec.Source = SourceSpec{Definition: &DefinitionSource{File: file}}
	} else {
		b.spec.Source = SourceSpec{Script: &ScriptSource{File: file, Prompts: b.inputPrompts}}
	}
	b.spec.Source.RequiresInput = len(b.inputPrompts) > 0
	b.embedSource(SourceFile{Name: meta.RecipeFileName, Data: data})

	rec, err := recipe.Parse(b.buildSource, bytes.NewReader(data))
	if err != nil {
		slog.Default().Debug("could not parse build source for metadata", "path", b.buildSource, "err", err)
		return
	}
	b.spec.Image.Description = rec.Description
	b.spec.Image.URL = rec.URL
	b.spec.Image.License = rec.License
	b.spec.Image.Redistribute = rec.Redistributable()
	b.spec.Image.Prefix = meta.Prefix(b.spec.Image.Name, b.spec.Image.Type)
	b.spec.Image.Env = envFromRecipe(rec.Env)
	b.spec.Image.Noarch = rec.Noarch()
}

// FromExternalSource creates a BuildObject from an external build script or def file: the `-f <script>.sh` / `.def` path.
//   - All overlays are stored in imagesDir.
//   - The name comes from WithName, else the script's #TARGET:, else the `-p` basename.
//   - `-p` is where the file goes; the name is what the payload is called, which fixes its /cnt/<name> prefix and, through key.Role, which dependencies count toward its equivalence.
//   - A path artifact's filename carries no naming claim.
func FromExternalSource(ctx context.Context, targetPrefix, source string, isApptainer bool, imagesDir string, update bool, opts ...Option) (*BuildObject, error) {
	nameVersion := filepath.Base(targetPrefix)
	nameVersion = module.Normalize(nameVersion)

	// Determine build type from source file extension
	isDef := isApptainer || strings.HasSuffix(source, ".def")
	isShell := strings.HasSuffix(source, ".sh") || strings.HasSuffix(source, ".bash")
	if isShell {
		if err := checkSourcePath(source); err != nil {
			return nil, err
		}
	}
	var declared, target string
	var deps []string
	// A script and a definition are read as a recipe is; a remote URI has no file to read.
	if isShell || strings.HasSuffix(source, ".def") {
		rec, name, err := readExternal(source)
		if err != nil {
			return nil, err
		}
		declared, target, deps = rec.DeclaredType, name, rec.Deps
	}
	if target != "" {
		nameVersion = target
	}
	nameVersion = nameFor(nameVersion, opts)

	// A definition is always os; a shell build follows the declared or
	// derived type.
	externalTyp := recipe.DeriveType(nameVersion, "", isDef, declared)

	// The same rules a catalog recipe answers to: only data may depend on
	// anything, and an edge is a name/version rather than an overlay path.
	if err := recipe.CheckDeps(nameVersion, externalTyp, deps); err != nil {
		return nil, err
	}
	// Checked after the type, so an app declaring #DEP: hears the more
	// fundamental refusal. Without #TARGET: the name is whatever the caller typed
	// after -p, which leaves the dependency's role — and so the artifact's
	// equivalence — decided by where the file was written. Silent history
	// classification is the trap; naming yourself is how an author opts into it.
	if target == "" && len(deps) > 0 {
		return nil, fmt.Errorf("%s declares #DEP: but no #TARGET:; an external build with dependencies must name itself", source)
	}

	targetDir := tmpRootForExternal(filepath.Dir(targetPrefix), externalTyp, isDef)
	if absDir, err := filepath.Abs(targetDir); err == nil {
		targetDir = absDir
	}
	ws := workspaceFor(nameVersion, targetDir, isDef)

	logging.FromContext(ctx).Debug("creating external build object",
		"nameVersion", nameVersion, "source", source,
		"targetPrefix", targetPrefix, "cntDir", ws.CntDir)

	base := &BuildObject{
		spec:        Spec{Image: ImageSpec{Name: nameVersion, Type: externalTyp}},
		ws:          ws,
		tgt:         targetFor(targetPrefix + ".sqf"),
		buildSource: source,
		fromFile:    true,
		update:      update,
		description: applyOptions(opts).description,
	}

	if err := base.refuseBusyLock(ctx); err != nil {
		return nil, err
	}

	// A script and a definition read their headers alike.
	if isShell {
		if err := base.parseScriptMetadata(ctx); err != nil {
			return nil, err
		}
	} else if isDef {
		if err := base.parseDefinitionMetadata(ctx); err != nil {
			return nil, err
		}
	}

	if isDef {
		base.buildType = BuildTypeDef
	} else if isShell {
		base.buildType = BuildTypeScript
	} else {
		return nil, fmt.Errorf("unknown source type for %s", source)
	}
	base.captureLocalSourceSpec(isDef)

	logging.FromContext(ctx).Debug("created external build object", "obj", base.String())
	return base, nil
}

// createConcreteType creates the appropriate concrete BuildObject type
// It determines whether to create a conda, def, or script build based on:
// - build source resolution: .def -> BuildTypeDef, shell script -> BuildTypeScript, not found -> conda
func createConcreteType(ctx context.Context, base *BuildObject, tmpDir string) (*BuildObject, error) {
	// Resolve build source - this determines the actual type based on file extension
	isConda, isContainer, err := resolveBuildSource(ctx, base, tmpDir)
	if err != nil {
		return nil, err
	}

	if isConda {
		if err := base.setupCondaFields(); err != nil {
			return nil, err
		}
		// A conda environment is self-contained software, whatever its name shape.
		base.spec.Image.Type = artifact.TypeApp
		base.buildType = BuildTypeConda
		base.setCondaSpec()
		return base, nil
	}

	if isContainer {
		// Before asDefinitionBuild, which records whether the build asks questions.
		if err := base.parseDefinitionMetadata(ctx); err != nil {
			return nil, err
		}
		base.asDefinitionBuild()
		return base, nil
	}

	// The entry may have declared a type the name shape does not imply, which
	// moves where the build works.
	base.retargetWorkspace()

	// It's a shell script (no extension or .sh/.bash)
	if err := base.parseScriptMetadata(ctx); err != nil {
		return nil, err
	}
	base.buildType = BuildTypeScript
	if base.spec.Source.BuildType() == "" {
		// A script given as a path, so resolution never opened a recipe.
		base.captureLocalSourceSpec(false)
	}
	return base, nil
}

// asDefinitionBuild sites the build as a definition — a sandbox directory on
// fast local scratch — and captures the Spec when resolution never opened a
// recipe. Call it after resolution: it reads the Spec's name.
func (b *BuildObject) asDefinitionBuild() {
	dir := tmpRootForDef()
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	b.ws = workspaceFor(b.spec.Image.Name, dir, true)
	b.buildType = BuildTypeDef
	if b.spec.Source.BuildType() == "" {
		// A definition given as a path or a scheme:// URI, so resolution never
		// opened a recipe to take the Spec from.
		b.captureLocalSourceSpec(true)
	}
}

// resolveBuildSource resolves the module through the catalog and reads its recipe. It writes nothing.
//   - Returns (isConda, isContainer, error).
//   - A name no source provides is conda's, not a failure.
//   - Recipe text comes back already expanded.
func resolveBuildSource(ctx context.Context, base *BuildObject, tmpDir string) (isConda bool, isContainer bool, err error) {
	// Channel-annotated packages (e.g. "bioconda::star") always go through conda.
	if base.condaChannelPkg != "" {
		return true, false, nil
	}

	// An explicit build source (a path or docker:// URI) bypasses resolution.
	if base.buildSource != "" {
		return false, strings.HasSuffix(base.buildSource, ".def"), nil
	}

	cat, err := config.OpenCatalog(ctx)
	if err != nil {
		return false, false, err
	}
	match, found, err := cat.Lookup(ctx, base.spec.Image.Name)
	if err != nil {
		return false, false, err
	}
	// After the lookup, which is what populates Err: an unreachable source is
	// skipped, and the next one — or conda — answers in its place.
	config.WarnUnreachableSources(ctx, cat)
	if !found {
		slog.Default().Debug("no recipe found, using conda", "name", base.spec.Image.Name)
		return true, false, nil
	}
	isContainer = strings.HasSuffix(match.Entry.Path, ".def")
	base.vars = match.Vars
	base.catalogSource = match.Source
	base.spec.Image.Type = match.Entry.Type

	// Descriptive metadata comes from the index entry, so it is available even
	// when the recipe itself is never opened (the installed-and-not-updating
	// case below returns early).
	base.spec.Image = ImageSpec{
		Name:        base.spec.Image.Name,
		Type:        match.Entry.Type,
		Description: match.Entry.Description,
		URL:         match.Entry.URL,
	}

	// Nothing to materialize for an overlay that already exists and is not
	// being updated — dependency walks reach installed nodes routinely. A store
	// build is filed beside it, so it needs the recipe.
	if !base.update && !base.storeOverflow && base.IsInstalled() {
		slog.Default().Debug("target already exists, skipping recipe fetch", "name", base.spec.Image.Name)
		return false, isContainer, nil
	}

	rec, err := cat.Open(ctx, base.spec.Image.Name, base.vars)
	if err != nil {
		return false, false, fmt.Errorf("failed to read recipe for %s: %w", base.spec.Image.Name, err)
	}
	// The #DEP: rules need the artifact's type. It comes from the recipe's name and file format, which only a recipe read from its source path carries.
	if err := recipe.CheckDeps(rec.Name, rec.Type, rec.Deps); err != nil {
		return false, false, err
	}
	if err := rec.BuildableOn(planArch(ctx)); err != nil {
		return false, false, err
	}

	if isContainer {
		base.asDefinitionBuild()
	} else {
		base.retargetWorkspace()
	}
	base.catalogRecipe = rec
	base.buildSource = base.ws.Source
	base.tempSource = true
	base.setAsked(rec.Asked(planArch(ctx)))
	base.tests, base.resources = rec.Tests, rec.Resources

	// The recipe is authoritative over the index entry, which can be stale.
	base.spec.Image.Type = rec.Type
	base.spec.Image.Description = rec.Description
	base.spec.Image.URL = rec.URL
	base.spec.Image.License = rec.License
	base.spec.Image.Redistribute = rec.Redistributable()
	base.spec.Dependencies = rec.Deps
	base.spec.Image.Prefix = meta.Prefix(base.spec.Image.Name, rec.Type)
	base.spec.Image.Env = envFromRecipe(rec.Env)
	base.spec.Image.Noarch = rec.Noarch()
	// rec.Text is the template, tokens intact — what the image embeds and what
	// a rebuild starts from. The expansion is what the build writes and runs, and
	// is never recorded; the variant is recorded as its selected values.
	source := SourceSpec{Script: &ScriptSource{
		File:    SourceFile{Name: filepath.Base(base.buildSource), Data: rec.Text},
		Prompts: rec.Prompts(planArch(ctx)),
	}}
	if isContainer {
		source = SourceSpec{Definition: &DefinitionSource{
			File: SourceFile{Name: filepath.Base(base.buildSource), Data: rec.Text},
		}}
	}
	source.Placeholders = selectedPlaceholders(rec)
	source.Vars = rec.Vars
	source.TargetTemplate = rec.TargetTemplate
	source.RequiresInput = len(rec.Prompts(planArch(ctx))) > 0
	source.Collection = match.Source.Desc.Source
	base.spec.Source = source
	base.embedSource(SourceFile{Name: meta.RecipeFileName, Data: rec.Text})
	slog.Default().Debug("resolved recipe", "name", base.spec.Image.Name, "source", match.Source.Name)

	return false, isContainer, nil
}

// selectedPlaceholders reduces an expanded recipe's PH map to the one value each
// placeholder was resolved to. Expand leaves a single-element list per name, so
// anything else is a recipe that was never a template.
func selectedPlaceholders(rec *recipe.Recipe) map[string]string {
	// Only an expanded variant has selections: it is no longer a template, and
	// keeps its #TARGET: as written.
	if rec.IsTemplate || rec.TargetTemplate == "" || len(rec.PH) == 0 {
		return nil
	}
	out := make(map[string]string, len(rec.PH))
	for name, values := range rec.PH {
		if len(values) == 1 {
			out[name] = values[0]
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// writeRecipeFile writes the runnable recipe to a temp file the build executes.
// A template is written expanded; what the image embeds is the template itself.
func writeRecipeFile(rec *recipe.Recipe, path string) (string, error) {
	if err := utils.MkdirAllShared(filepath.Dir(path)); err != nil {
		return "", fmt.Errorf("failed to create tmp directory: %w", err)
	}

	file, err := utils.CreateFileWritable(path)
	if err != nil {
		return "", fmt.Errorf("failed to create %s: %w", path, err)
	}
	defer file.Close()
	if _, err := file.Write(rec.Script()); err != nil {
		return "", fmt.Errorf("failed to write %s: %w", path, err)
	}
	utils.ShareWithParentGroup(path)
	return path, nil
}
