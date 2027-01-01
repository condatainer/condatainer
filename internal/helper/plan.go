package helper

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
)

// RunPlan is the resolved, validated state of a helper invocation.
// PlanRun produces it; ExecutePlan consumes it.
type RunPlan struct {
	Options       RunOptions
	Header        helperscript.Header
	Spec          *model.ResourceSpec
	Scheduler     model.Client
	UserOverlays  []string
	NamedOverlays []string
	// Slots lists each bound #SLOT:, in the order declared, with the overlay it mounts.
	Slots []SlotMount
	// Optional lists each optional #DEP: line, in the order written, with the overlay it resolved to.
	Optional []OptionalMount
	// Params is every parameter's value, which the job exports.
	Params map[string]string
	// Given is what history records: the values given, without the ones equal to their default.
	Given        map[string]string
	ContainerCmd string
	// Prepare is what the job installs before the helper.
	Prepare Preparation
	// EnvVars are the #ENV_VAR: lines the job adds to the .env of the environment overlay.
	EnvVars []meta.EnvVar
	// Steps are what the job runs before the helper.
	Steps []JobStep
	// URLMode is how the run's link reaches the app, fixed at submit.
	URLMode string
}

// submits reports whether the run becomes a scheduler job.
func (p *RunPlan) submits() bool { return p.Scheduler != nil }

// NeedsServer reports whether only a server of the user's own can open the run.
func (p *RunPlan) NeedsServer() bool { return !openedBySite(p.URLMode, !p.submits()) }

// ErrMissingParam lists the required #PARAM: parameters that were not given. An *ErrMissingValues holds it.
type ErrMissingParam struct {
	Params []helperscript.Param
}

func (e *ErrMissingParam) Error() string {
	names := make([]string, len(e.Params))
	for i, p := range e.Params {
		names[i] = p.Name
	}
	return "missing required parameter: " + strings.Join(names, ", ")
}

// ErrMissingValues is returned by PlanRun when a required parameter or a slot with no default has no value.
//   - Both kinds are reported together. errors.As finds the *ErrMissingParam and the *mount.UnboundError it holds.
//   - Env is the *ErrEnvMissing found at the same time, or nil. Its text is not in Error().
type ErrMissingValues struct {
	Params []helperscript.Param
	Slots  []mount.Decl
	Env    *ErrEnvMissing
}

func (e *ErrMissingValues) Error() string {
	var parts []string
	if len(e.Params) > 0 {
		parts = append(parts, (&ErrMissingParam{Params: e.Params}).Error())
	}
	if len(e.Slots) > 0 {
		parts = append(parts, (&mount.UnboundError{Slots: e.Slots}).Error())
	}
	return strings.Join(parts, "; ")
}

func (e *ErrMissingValues) Unwrap() []error {
	var errs []error
	if len(e.Params) > 0 {
		errs = append(errs, &ErrMissingParam{Params: e.Params})
	}
	if len(e.Slots) > 0 {
		errs = append(errs, &mount.UnboundError{Slots: e.Slots})
	}
	if e.Env != nil {
		errs = append(errs, e.Env)
	}
	return errs
}

// ErrNoWalltime is a run whose script, saved defaults and options give no walltime.
var ErrNoWalltime = errors.New("no walltime is set")

// ErrSingletonRunning indicates the script is marked #SINGLETON: true and at
// least one instance is already running. Existing holds the running instances.
type ErrSingletonRunning struct {
	Existing []*HelperRun
}

func (e *ErrSingletonRunning) Error() string {
	return "helper is already running"
}

// ErrEnvInUse signals that the chosen writable overlay is locked by another
// process. The conflicting path is preserved so callers can render a useful
// message.
type ErrEnvInUse struct {
	Path string
	// Helper is the queued or running helper that has it, or nil.
	Helper *HelperRun
}

func (e *ErrEnvInUse) Error() string {
	msg := "environment overlay in use: " + e.Path
	if e.Helper != nil {
		msg += " (helper " + e.Helper.ID + ")"
	}
	return msg
}

// How an #ENV_PACKAGE: package stands in an environment, as PackageStatus.State.
const (
	PackageOK      = "ok"      // installed, within its range
	PackageOutside = "outside" // installed, outside min= or max=
	PackageAbsent  = "absent"  // not installed
)

// PackageStatus is one #ENV_PACKAGE: against an environment.
type PackageStatus struct {
	Package   helperscript.Package
	Installed string // the installed version, or "" when the package is absent
	State     string
}

// ErrMissingPackages is returned by PlanRun when #ENV_PACKAGE: packages are missing from the conda environment inside EnvImg, or outside their range.
//   - Statuses holds every package of the helper, in the order written, the satisfied ones too.
type ErrMissingPackages struct {
	EnvImg   string
	Statuses []PackageStatus
}

func (e *ErrMissingPackages) Error() string {
	var lines []string
	for _, st := range e.Statuses {
		switch st.State {
		case PackageAbsent:
			lines = append(lines, st.Package.Name+" (not installed)")
		case PackageOutside:
			lines = append(lines, fmt.Sprintf("%s %s (outside %s)", st.Package.Name, st.Installed, PackageRange(st.Package)))
		}
	}
	return fmt.Sprintf("conda packages not satisfied in %s:\n  %s", e.EnvImg, strings.Join(lines, "\n  "))
}

// ErrEnvMissing is returned by PlanRun when the helper needs a writable environment overlay and none is found.
//   - Path is the .img that is missing.
//   - Snapshot is the read-only env.sqf found where the .img should be, or "" when nothing is found.
//   - Packages is every #ENV_PACKAGE: of the helper, read from the snapshot when there is one, else all absent.
type ErrEnvMissing struct {
	Path     string
	Snapshot string
	Packages []PackageStatus
}

func (e *ErrEnvMissing) Error() string {
	if e.Snapshot != "" {
		return fmt.Sprintf("writable environment overlay missing: %s is read-only", e.Snapshot)
	}
	return "writable environment overlay missing: " + e.Path
}

// PlanRun validates and resolves opts into a RunPlan without any user I/O. The caller fills opts first: its flags, a rerun and the saved defaults.
//   - It installs nothing: the job restores the missing pins and creates the missing names. One the job may not install is an *ErrNotPreparable.
//   - Returns typed errors (*ErrMissingValues, *ErrSingletonRunning, *ErrEnvInUse, *ErrEnvMissing, *ErrMissingPackages) so callers can react contextually.
//   - Other errors are plain.
//   - A relative environment overlay is read from opts.CWD, where the job reads it.
//   - The checks run in this order: params and slots with no value, the env overlay and its packages, then the overlays and the root.
//   - A missing env overlay is found beside missing values, in *ErrMissingValues.Env.
//   - On an error after the script is read, the plan comes back beside it with what was resolved so far: the options, the header, the resources and the parameters, and the slots that bound, which name no overlay yet.
func PlanRun(ctx context.Context, opts RunOptions) (*RunPlan, error) {
	logger := logging.FromContext(ctx)
	if opts.EnvImg != "" && !filepath.IsAbs(opts.EnvImg) {
		opts.EnvImg = filepath.Join(utils.ResolveWD(opts.CWD), opts.EnvImg)
	}

	h, err := helperscript.Read(opts.ScriptPath)
	var bad *notation.FileError
	if errors.As(err, &bad) {
		return nil, bad // it names the script itself
	}
	if err != nil {
		return nil, fmt.Errorf("helper %s: %w", opts.ScriptName, err)
	}
	plan := &RunPlan{Options: opts, Header: h}
	plan.Scheduler, _ = detectScheduler(opts.NoSubmit)
	var shell model.ShellSettings
	if plan.Scheduler != nil {
		script := &model.ScriptSpecs{Spec: resolveSpec(h.Resources, shell, nil)}
		if shell, err = scheduler.ShellSettings(plan.Scheduler.Kind(), script); err != nil {
			return plan, err
		}
	}
	plan.Spec = resolveSpec(h.Resources, shell, opts.Resources)

	urlMode, err := resolveURLMode(opts.ScriptName, h.URLMode)
	if err != nil {
		return plan, err
	}
	plan.URLMode = urlMode

	// A singleton script forbids a second instance.
	if h.Singleton {
		running, _ := RunningHelpers(opts.ScriptName)
		if len(running) > 0 {
			return plan, &ErrSingletonRunning{Existing: running}
		}
	}

	// CheckRequiredOverlays logs whether this resolved through a project's
	// lock or by installed name. cwd matches what ExecutePlan anchors the
	// launch at: opts.CWD, else wherever this process itself is running.
	cwd := opts.CWD
	if cwd == "" {
		cwd, _ = os.Getwd()
	}

	if opts.EnvChange != nil {
		if err := opts.EnvChange.check(opts.EnvImg); err != nil {
			return plan, err
		}
	}
	// Refused before anything is prepared: the job could not open an overlay another helper writes.
	if utils.IsImg(opts.EnvImg) {
		if other := helperUsingEnv(opts.EnvImg); other != nil {
			return plan, &ErrEnvInUse{Path: opts.EnvImg, Helper: other}
		}
	}

	params, err := ResolveParams(h.Params, opts.Params)
	plan.Params = params
	var missingParam *ErrMissingParam
	if err != nil && !errors.As(err, &missingParam) {
		return plan, err
	}
	plan.Given = givenParams(h.Params, opts.Params)

	// A slot with no value is found before any overlay is restored or built, and reported with the parameters.
	var unbound *mount.UnboundError
	if len(h.Slots) > 0 || len(opts.Slots) > 0 {
		distro, pinned, err := slotContext(cwd, opts.NoProject)
		if err != nil {
			return plan, err
		}
		bindings, err := mount.Bind(h.Slots, opts.Slots, distro, pinned)
		if err != nil && !errors.As(err, &unbound) {
			return plan, err
		}
		for _, b := range bindings {
			if b.Bound() {
				plan.Slots = append(plan.Slots, SlotMount{Binding: b})
			}
		}
	}
	if missingParam != nil || unbound != nil {
		missing := &ErrMissingValues{}
		if missingParam != nil {
			missing.Params = missingParam.Params
		}
		if unbound != nil {
			missing.Slots = unbound.Slots
		}
		if h.EnvRequired && !utils.IsImg(opts.EnvImg) {
			errors.As(envMissing(h, opts.EnvImg, cwd), &missing.Env)
		}
		return plan, missing
	}
	// Refused before anything is restored or built, and before a job that could only fail on it.
	if err := CheckOverlays(ctx, opts.CWD, opts.Overlays, opts.NoProject); err != nil {
		return plan, err
	}

	// A pinned env.sqf the job restores cannot be read now, so neither can its packages.
	var prep Preparation
	restoresEnv, err := prepareEnv(ctx, cwd, opts.EnvImg, opts.NoProject, &prep)
	if err != nil {
		return plan, err
	}
	var envMounts []project.Mount
	if !restoresEnv {
		if envMounts, err = envPins(ctx, opts.CWD, opts.EnvImg, opts.NoProject); err != nil {
			return plan, err
		}
	}
	for _, m := range envMounts {
		noteUnpinned(ctx, m.Written, m)
	}

	if opts.EnvImg != "" {
		st, err := CheckEnv(ctx, opts.EnvImg)
		if err != nil {
			return plan, fmt.Errorf("checking environment overlay: %w", err)
		}
		if st.InUse {
			return plan, &ErrEnvInUse{Path: opts.EnvImg}
		}
		if st.Exists && st.Writable {
			if err := checkOverlayIntegrity(ctx, opts.EnvImg); err != nil {
				return plan, err
			}
		}
	}

	// A writable environment overlay is needed, not just installed packages: a
	// resolved env.sqf alone (ResolveEnvOverlayInDir's read-only fallback)
	// does not satisfy it.
	if h.EnvRequired && !utils.IsImg(opts.EnvImg) {
		return plan, envMissing(h, opts.EnvImg, cwd)
	}

	if !restoresEnv {
		if err := opts.EnvChange.unmet(CheckHelperPackages(h.Packages, opts.EnvImg)); err != nil {
			return plan, err
		}
	}

	opts.ExtraBinds = append(opts.ExtraBinds, h.Binds...)

	userOverlays := opts.Overlays
	namedOverlays, err := CheckRequiredOverlays(ctx, cwd, depDecls(h.Deps, false), opts.NoProject, &prep)
	if err != nil {
		return plan, err
	}
	optional, err := prep.optionalOverlays(ctx, cwd, depDecls(h.Deps, true), opts.NoProject)
	if err != nil {
		return plan, err
	}
	distro, _, err := slotContext(cwd, opts.NoProject)
	if err != nil {
		return plan, err
	}
	for i, o := range optional {
		if o.Path == "" && slices.Contains(opts.InstallOptional, o.Name) {
			name, err := buildName(ctx, distro, o.Name)
			if err != nil {
				return plan, fmt.Errorf("%s: %w", o.Name, err)
			}
			prep.addOverlay(name)
			optional[i].Path = name
			logger.Info("Optional overlay, installed by the job", "overlay", name)
			continue
		}
		if o.Path == "" {
			logger.Info("Optional overlay not installed, skipped", "overlay", o.Name)
			continue
		}
		logger.Info("Optional overlay mounted", "overlay", o.Name, "path", o.Path)
	}
	slots, err := ResolveSlots(ctx, cwd, h.Slots, opts.Slots, opts.NoProject, &prep)
	if err != nil {
		return plan, err
	}
	mounted := declaredOverlays(h.Deps, namedOverlays, optional, slots)
	if len(mounted) > 0 {
		opts.Overlays = append(mounted, opts.Overlays...)
	}

	if plan.Spec.Time == 0 {
		return plan, ErrNoWalltime
	}

	if err := prepareRoot(ctx, cwd, opts.NoProject, &prep); err != nil {
		return plan, err
	}
	plan.Prepare = prep
	if err := prep.check(ctx); err != nil {
		return plan, err
	}
	containerCmd, err := buildCondatainerCmd(opts, plan.Spec)
	if err != nil {
		return plan, err
	}

	if utils.IsImg(opts.EnvImg) {
		if plan.EnvVars, err = container.UnsetEnvVars(opts.EnvImg, h.EnvVars); err != nil {
			return plan, err
		}
	}

	exe, err := os.Executable()
	if err != nil {
		return plan, fmt.Errorf("could not locate condatainer binary: %w", err)
	}
	plan.Steps = append(prep.steps(exe, opts.NoProject), envSteps(exe, opts, h.Packages, plan.EnvVars)...)

	plan.Options = opts
	plan.UserOverlays = userOverlays
	plan.NamedOverlays = namedOverlays
	plan.Slots = slots
	plan.Optional = optional
	plan.ContainerCmd = containerCmd
	return plan, nil
}

// envMissing is the refusal of a helper that needs a writable environment overlay and has none.
//   - Only an env.sqf found is a snapshot, whose packages are read. Anything else is nothing found, and the missing .img is env.img in the directory.
func envMissing(h helperscript.Header, envImg, cwd string) error {
	e := &ErrEnvMissing{Path: filepath.Join(utils.ResolveWD(cwd), "env.img")}
	var installed map[string]string
	if utils.IsSqf(envImg) {
		e.Snapshot = envImg
		e.Path = strings.TrimSuffix(envImg, filepath.Ext(envImg)) + ".img"
		installed, _ = container.PairedPackages(envImg)
	}
	e.Packages = PackageStatuses(h.Packages, installed)
	return e
}

// ExecutePlan submits the helper job, or runs it headless, and records a "pending"/"starting" history entry.
//   - It returns the helper ID and does not wait for ready or done.
//   - Progress goes through logging.FromContext(ctx). The job's own output goes to job.log in the state dir.
//   - ctx bounds only submission. The launched job is detached and outlives the caller.
func ExecutePlan(ctx context.Context, plan *RunPlan) (string, error) {
	if plan == nil {
		return "", errors.New("nil plan")
	}
	logger := logging.FromContext(ctx)

	cwd := plan.Options.CWD
	if cwd == "" {
		cwd, _ = os.Getwd()
	}

	// Generate the helper ID on the login node before submission so the state
	// directory is known upfront. newHelperID also creates the state dir.
	helperID := newHelperID(plan.Options.ScriptName)
	stateDir := config.GetHelperStateDir(helperID)

	wrapperPath, err := generateWrapper(
		helperID, plan.Options.ScriptName, cwd, plan.Options.ScriptPath, stateDir,
		plan.Options.Account, plan.Options.Partition, plan.Options.ExcludeNodes,
		plan.Spec.Time, exportedParams(plan.Header.Params, plan.Params), plan.Spec, plan.Scheduler, plan.ContainerCmd, plan.Options.ExtraBinds, plan.URLMode, plan.Steps...,
	)
	if err != nil {
		os.RemoveAll(stateDir)
		return "", fmt.Errorf("generating wrapper: %w", err)
	}

	if plan.submits() {
		logger.Info("Submitting helper job", "name", plan.Options.ScriptName)
		jobID, err := plan.Scheduler.Submit(ctx, wrapperPath, nil)
		if errors.Is(err, model.ErrJobIDUnknown) {
			// The job may run, and it needs its state directory.
			return "", err
		}
		if err != nil {
			os.RemoveAll(stateDir)
			return "", fmt.Errorf("job submission failed: %w", err)
		}
		run := newHelperRun(helperID, plan.Options.ScriptName, jobID.String(), cwd, plan.Spec.Time,
			plan.Options, plan.UserOverlays, plan.Spec, plan.Given, "pending", string(plan.Scheduler.Kind().Type))
		run.URLMode = plan.URLMode
		run.Slots = plan.SlotNames()
		recordRun(ctx, run)
		recordSharedUsage(cwd, plan, run.Overlays)
		logger.Info("Helper submitted", "id", helperID)
		return helperID, nil
	}

	logger.Info("Starting helper headless", "name", plan.Options.ScriptName)
	go pruneStaleTmpdirs()
	// Run detached, like a scheduler job: a new session (Setsid) not tied to ctx,
	// so it outlives the server. The job ends only via `helper stop`
	// (KillHeadlessProcess) or the wrapper's walltime watchdog. Output goes to
	// job.log, so stdout/stderr are discarded (nil -> /dev/null).
	cmd := exec.Command("bash", wrapperPath)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		os.RemoveAll(stateDir)
		return "", fmt.Errorf("starting helper: %w", err)
	}
	run := newHelperRun(helperID, plan.Options.ScriptName, "", cwd, plan.Spec.Time,
		plan.Options, plan.UserOverlays, plan.Spec, plan.Given, "starting", "local")
	run.URLMode = plan.URLMode
	run.Slots = plan.SlotNames()
	recordRun(ctx, run)
	recordSharedUsage(cwd, plan, run.Overlays)
	// Reap the child while the caller lives; init reaps it afterwards.
	go func() { _ = cmd.Wait() }()
	return helperID, nil
}

// recordRun adds a launched run to the history. A failure is a warning, since the helper already runs.
func recordRun(ctx context.Context, run *HelperRun) {
	err := AppendHistory(run)
	if err == nil {
		return
	}
	what := run.ID
	if run.JobID != "" {
		what += " (job " + run.JobID + ")"
	}
	logging.FromContext(ctx).Warn(fmt.Sprintf("%s is started but not recorded, so no status or dashboard shows it: %v", what, err))
}

// recordSharedUsage records this launch's required and added overlays in the
// project's shared history when cwd stands inside one. It is best-effort: a launch
// that already started must not fail because of it.
// A launch that ignored the project records nothing there, since the project did not solve it.
func recordSharedUsage(cwd string, plan *RunPlan, overlays []string) {
	if plan.Options.NoProject {
		return
	}
	standing, err := project.StandingAt(cwd)
	if err != nil || standing == nil {
		return
	}
	location, err := filepath.Rel(standing.Root, cwd)
	if err != nil {
		return
	}
	_ = RecordUsed(standing.Root, plan.Options.ScriptName, filepath.ToSlash(location),
		depDecls(plan.Header.Deps, false), overlays, plan.SlotNames())
}

// depDecls lists the #DEP: lines that are optional, or the ones that are not, as their declarations, in the order written.
func depDecls(lines []mount.DepLine, optional bool) []string {
	var out []string
	for _, l := range lines {
		if l.Optional == optional {
			out = append(out, l.String())
		}
	}
	return out
}
