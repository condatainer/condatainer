package helper

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/utils"
)

// RunPlan is the resolved, validated state of a helper invocation.
// PlanRun produces it; ExecutePlan consumes it.
type RunPlan struct {
	Options       RunOptions
	Header        helperscript.Header
	Spec          *scheduler.ResourceSpec
	Scheduler     scheduler.Scheduler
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
}

// ErrMissingParam is returned by PlanRun when a required #PARAM: is not given. The server returns HTTP 400.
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

// ErrSingletonRunning indicates the script is marked #SINGLETON: true and at
// least one instance is already running. CLI prints "already running"; server
// returns HTTP 409.
type ErrSingletonRunning struct {
	Existing []*HelperRun
}

func (e *ErrSingletonRunning) Error() string {
	return fmt.Sprintf("singleton helper already running (%d instance(s))", len(e.Existing))
}

// ErrEnvInUse signals that the chosen writable overlay is locked by another
// process. The conflicting path is preserved so callers can render a useful
// message.
type ErrEnvInUse struct {
	Path string
}

// ErrMissingPackages is returned by PlanRun when #ENV_PACKAGE: packages are missing from the conda environment inside EnvImg, or outside their range.
type ErrMissingPackages struct {
	EnvImg   string
	Packages []helperscript.Package // the packages missing or outside their range, in the order written
	Messages []string               // one per package: what is wrong with it
}

func (e *ErrMissingPackages) Error() string {
	return fmt.Sprintf("conda packages not satisfied in %s:\n  %s",
		e.EnvImg, strings.Join(e.Messages, "\n  "))
}

func (e *ErrEnvInUse) Error() string {
	return "env overlay in use: " + e.Path
}

// PlanRun validates and resolves opts into a RunPlan without any user I/O. All prompts (param menus, resource menus, history menu, guided overlay creation) are the caller's responsibility — fill opts first.
//   - It restores the missing pins and builds the missing names before it resolves them.
//   - Returns typed errors (*ErrMissingParam, *ErrSingletonRunning, *ErrEnvInUse) so callers can react contextually.
//   - Other errors are plain.
func PlanRun(ctx context.Context, opts RunOptions) (*RunPlan, error) {
	logger := logging.FromContext(ctx)

	h, err := helperscript.Read(opts.ScriptPath)
	var bad *notation.FileError
	if errors.As(err, &bad) {
		return nil, bad // it names the script itself
	}
	if err != nil {
		return nil, fmt.Errorf("helper %s: %w", opts.ScriptName, err)
	}

	// Singleton scripts forbid a second instance regardless of ForceNew:
	// --new and --force print an error instead.
	if h.Singleton {
		running, _ := RunningHelpers(opts.ScriptName)
		if len(running) > 0 {
			return nil, &ErrSingletonRunning{Existing: running}
		}
	}

	params, err := ResolveParams(h.Params, opts.Params)
	if err != nil {
		return nil, err
	}

	// Refused before anything is restored or built, and before a job that could only fail on it.
	if err := CheckOverlays(ctx, opts.CWD, opts.Overlays, opts.NoProject); err != nil {
		return nil, err
	}

	if err := RestorePins(ctx, h, opts); err != nil {
		return nil, err
	}

	envMounts, err := envPins(ctx, opts.CWD, opts.EnvImg, opts.NoProject)
	if err != nil {
		return nil, err
	}
	for _, m := range envMounts {
		noteUnpinned(ctx, m.Written, m)
	}

	if opts.EnvImg != "" {
		logger.Info("Checking env overlay", "path", opts.EnvImg)
		st, err := CheckEnv(ctx, opts.EnvImg)
		if err != nil {
			return nil, fmt.Errorf("checking env overlay: %w", err)
		}
		if st.InUse {
			return nil, &ErrEnvInUse{Path: opts.EnvImg}
		}
		if st.Exists && st.Writable {
			if err := checkOverlayIntegrity(ctx, opts.EnvImg); err != nil {
				return nil, fmt.Errorf("overlay integrity check failed: %w", err)
			}
		}
	}

	opts.ExtraBinds = append(opts.ExtraBinds, h.Binds...)

	userOverlays := opts.Overlays
	// CheckRequiredOverlays logs whether this resolved through a project's
	// lock or by installed name. cwd matches what ExecutePlan anchors the
	// launch at: opts.CWD, else wherever this process itself is running.
	cwd := opts.CWD
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	namedOverlays, err := CheckRequiredOverlays(ctx, cwd, depDecls(h.Deps, false), opts.NoProject)
	if err != nil {
		return nil, err
	}
	optional, err := ResolveOptionalOverlays(ctx, cwd, depDecls(h.Deps, true), opts.NoProject)
	if err != nil {
		return nil, err
	}
	for _, o := range optional {
		if o.Path == "" {
			logger.Info("Optional overlay not installed, skipped", "overlay", o.Name)
			continue
		}
		logger.Info("Optional overlay mounted", "overlay", o.Name, "path", o.Path)
	}
	slots, err := ResolveSlots(ctx, cwd, h.Slots, opts.Slots, opts.NoProject)
	if err != nil {
		return nil, err
	}
	mounted := declaredOverlays(h.Deps, namedOverlays, optional, slots)
	if len(mounted) > 0 {
		opts.Overlays = append(mounted, opts.Overlays...)
	}

	// A writable environment overlay is needed, not just installed packages: a
	// resolved env.sqf alone (ResolveEnvOverlayInDir's read-only fallback)
	// does not satisfy it.
	if h.EnvRequired && !utils.IsImg(opts.EnvImg) {
		if utils.IsSqf(opts.EnvImg) {
			return nil, fmt.Errorf("writable environment overlay missing: %s is read-only", opts.EnvImg)
		}
		return nil, errors.New("writable environment overlay missing")
	}

	if err := CheckHelperPackages(h.Packages, opts.EnvImg); err != nil {
		return nil, err
	}

	sched, _ := detectScheduler(opts.NoSubmit)
	spec := resolveSpec(h.Resources, opts.Resources)
	if spec.Time == 0 {
		return nil, fmt.Errorf("walltime is required for helpers — set #TIME: in the script or pass walltime explicitly")
	}

	if err := checkRoot(ctx, cwd, opts.NoProject); err != nil {
		return nil, err
	}
	containerCmd, err := buildCondatainerCmd(opts, spec)
	if err != nil {
		return nil, err
	}

	return &RunPlan{
		Options:       opts,
		Header:        h,
		Spec:          spec,
		Scheduler:     sched,
		UserOverlays:  userOverlays,
		NamedOverlays: namedOverlays,
		Slots:         slots,
		Optional:      optional,
		Params:        params,
		Given:         givenParams(h.Params, opts.Params),
		ContainerCmd:  containerCmd,
	}, nil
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

	// Pre-create bind source directories that reference the state dir, so
	// Apptainer can mount them before the helper script runs.
	// Only absolute paths (after $CNT_HELPER_STATE_DIR substitution) are created;
	// sources with remaining $VAR references (e.g. $HOME on the compute node) are skipped.
	stateDirVar := strings.NewReplacer("${CNT_HELPER_STATE_DIR}", stateDir, "$CNT_HELPER_STATE_DIR", stateDir)
	for _, b := range plan.Options.ExtraBinds {
		src, _, _ := strings.Cut(b, ":")
		src = stateDirVar.Replace(src)
		if filepath.IsAbs(src) {
			_ = utils.MkdirAllShared(src)
		}
	}

	wrapperPath, err := generateWrapper(
		helperID, plan.Options.ScriptName, cwd, plan.Options.ScriptPath, stateDir,
		plan.Options.Account, plan.Options.Partition, plan.Options.ExcludeNodes,
		plan.Spec.Time, exportedParams(plan.Header.Params, plan.Params), plan.Spec, plan.Scheduler, plan.ContainerCmd,
	)
	if err != nil {
		os.RemoveAll(stateDir)
		return "", fmt.Errorf("generating wrapper: %w", err)
	}

	if plan.Scheduler != nil && plan.Scheduler.IsAvailable() {
		logger.Info("Submitting helper job", "name", plan.Options.ScriptName)
		jobID, err := plan.Scheduler.Submit(ctx, wrapperPath, nil)
		if err != nil {
			os.RemoveAll(stateDir)
			return "", fmt.Errorf("job submission failed: %w", err)
		}
		run := newHelperRun(helperID, plan.Options.ScriptName, jobID, cwd, plan.Spec.Time,
			plan.Options, plan.UserOverlays, plan.Spec, plan.Given, "pending", string(plan.Scheduler.GetType()))
		run.Slots = plan.SlotNames()
		_ = AppendHistory(run)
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
	run.Slots = plan.SlotNames()
	_ = AppendHistory(run)
	recordSharedUsage(cwd, plan, run.Overlays)
	// Reap the child while the caller lives; init reaps it afterwards.
	go func() { _ = cmd.Wait() }()
	return helperID, nil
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
