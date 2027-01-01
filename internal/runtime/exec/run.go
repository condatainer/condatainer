package exec

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/runtime/apptainer"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/runtime/hostrun"
	"github.com/condatainer/condatainer/internal/utils"
)

// Diagnostic is a non-fatal execution message returned to presentation layers.
type Diagnostic struct {
	Level   string
	Message string
}

// Plan is a prepared container execution. Call Close if RunPrepared is not used.
type Plan struct {
	Options     Options
	Setup       *container.SetupResult
	Fakeroot    bool
	Bin         apptainer.Bin // The apptainer the plan runs
	EnvList     []string
	Diagnostics []Diagnostic
	ExecOptions *apptainer.ExecOptions
	LockPaths   []string // Images RunPrepared holds a read lock on while the container runs
	HostRun     *hostrun.Relay

	locks []*image.Lock
}

// Close releases resources acquired during Prepare and RunPrepared.
func (p *Plan) Close() {
	if p == nil {
		return
	}
	for _, l := range p.locks {
		l.Close()
	}
	p.locks = nil
	p.HostRun.Close()
	p.HostRun = nil
}

// Prepare resolves and validates container execution inputs without printing.
func Prepare(ctx context.Context, options Options) (*Plan, error) {
	options, err := options.ensureDefaults()
	if err != nil {
		return nil, err
	}

	// Use shared container setup logic
	setupResult, err := container.Setup(container.SetupConfig{
		Overlays:       options.Overlays,
		WritableImg:    options.WritableImg,
		EnvSettings:    options.EnvSettings,
		BindPaths:      options.BindPaths,
		Fakeroot:       options.Fakeroot,
		ApptainerFlags: options.ApptainerFlags,
		GpuRequested:   options.GpuRequested,
		Isolated:       options.Isolated,
		Workdir:        options.Workdir,
	})
	if err != nil {
		return nil, err
	}

	options, err = options.resolveBaseImage(setupResult.Root)
	if err != nil {
		return nil, err
	}

	// Auto-enable fakeroot if needed for writable .img
	fakeroot, fakerootDiagnostics, err := container.AutoEnableFakeroot(setupResult.LastImg, setupResult.WritableImg, setupResult.Fakeroot)
	if err != nil {
		return nil, err
	}

	// Resolved last, once fakeroot is final: fakeroot (explicit or
	// auto-enabled) is refused inside a container.
	bin, err := apptainer.Resolve(apptainer.Need{Fakeroot: fakeroot, Overlays: true, Union: mountsReadOnlyImg(setupResult.OverlayArgs)})
	if err != nil {
		if config.IsInsideContainer() {
			return nil, fmt.Errorf("cannot start a nested container: %w", err)
		}
		return nil, err
	}

	if setupResult.WritableImg && utils.IsImg(setupResult.LastImg) {
		if err := bin.CheckWritableImg(); err != nil {
			return nil, fmt.Errorf("cannot mount %s for writing: %w", filepath.Base(setupResult.LastImg), err)
		}
	}

	logger := logging.FromContext(ctx)
	logger.Debug("prepared exec setup",
		"overlays", setupResult.Overlays,
		"bind_paths", setupResult.BindPaths,
		"overlay_mounts", setupResult.OverlayArgs,
		"env", envNames(setupResult.EnvList),
		"command", strings.Join(options.Command, " "),
		"env_overrides", envNames(options.EnvSettings),
	)

	diagnostics := make([]Diagnostic, 0, len(setupResult.Diagnostics)+len(fakerootDiagnostics))
	for _, d := range setupResult.Diagnostics {
		diagnostics = append(diagnostics, Diagnostic{Level: d.Level, Message: d.Message})
	}
	for _, d := range fakerootDiagnostics {
		diagnostics = append(diagnostics, Diagnostic{Level: d.Level, Message: d.Message})
	}

	// The images held under a read lock while the container runs, so a concurrent remove or update refuses them.
	var lockPaths []string
	for _, ol := range setupResult.Overlays {
		// Skip .img files: Apptainer locks them itself during execution, so
		// acquiring our own lock would conflict. They are pre-checked via
		// container.Setup() → CheckAvailable() before exec starts.
		if utils.FileExists(ol) && !utils.DirExists(ol) && !utils.IsImg(ol) {
			lockPaths = append(lockPaths, ol)
		}
	}
	if utils.FileExists(options.BaseImage) {
		lockPaths = append(lockPaths, options.BaseImage)
	}

	envList := setupResult.EnvList

	// A mounted overlay's activate.d is shell script, not a static list, so
	// apptainer's own --env can't express it: the command is rewrapped to
	// source it (and define the mm helper) first. Skipped when neither
	// contributes anything for this mount.
	preamble := container.ActivationScript(setupResult.Overlays, setupResult.EnvMounted, options.Activation)
	preamble += container.MMHelperScript(setupResult.EnvMounted)
	if preamble != "" {
		options.Command = wrapWithActivation(preamble, options.Command)
	}

	// The host-run relay is opened last, once nothing after it can fail and leave it running.
	bind := setupResult.BindPaths
	unsetEnv := setupResult.UnsetEnv
	var dropBinds []string
	relay, relayErr := hostrun.Open(options.HostRun)
	if relayErr != nil {
		diagnostics = append(diagnostics, Diagnostic{Level: "warn", Message: "host-run is not available in this container: " + relayErr.Error()})
	}
	if relay != nil {
		bind = append(slices.Clone(bind), relay.Dir()+":"+hostrun.ContainerDir)
		envList = append(slices.Clone(envList), hostrun.EnvSock+"="+hostrun.ContainerSock)
	} else {
		drop, unset := inheritedHostRun()
		dropBinds = drop
		unsetEnv = append(slices.Clone(unsetEnv), unset...)
	}

	opts := &apptainer.ExecOptions{
		Bin:              bin,
		Bind:             bind,
		DropBinds:        dropBinds,
		NoInheritedBinds: options.Isolated,
		Overlay:          setupResult.OverlayArgs,
		Env:              envList,
		UnsetEnv:         unsetEnv,
		Fakeroot:         fakeroot,
		Additional:       setupResult.ApptainerFlags,
		StopGrace:        options.StopGrace,
		StopAll:          options.StopAll,
	}

	return &Plan{
		Options:     options,
		Setup:       setupResult,
		Fakeroot:    fakeroot,
		Bin:         bin,
		EnvList:     envList,
		Diagnostics: diagnostics,
		ExecOptions: opts,
		LockPaths:   lockPaths,
		HostRun:     relay,
	}, nil
}

// mountsReadOnlyImg reports whether an --overlay argument mounts an .img, or a directory with the layout of one, read-only.
func mountsReadOnlyImg(overlayArgs []string) bool {
	return slices.ContainsFunc(overlayArgs, func(arg string) bool {
		path, readOnly := strings.CutSuffix(arg, ":ro")
		return readOnly && (utils.IsImg(path) || utils.DirExists(path))
	})
}

// commandCheck stops with exit code 127 when the container has no command of the name. A path is left to exec, which reports it.
const commandCheck = `case $1 in
  */*) ;;
  *) type -P -- "$1" >/dev/null || { printf '%s: command not found in the container\n' "$1" >&2; exit 127; } ;;
esac
`

// wrapWithActivation rewraps command into one bash -c invocation that runs
// activation first, then execs the original command/argv in its place —
// activation is shell script sourced into the running shell, so it must run
// ahead of the real command inside the same process rather than as a
// separate step.
func wrapWithActivation(activation string, command []string) []string {
	script := activation + commandCheck + "exec \"$@\"\n"
	return append([]string{"bash", "-c", script, "cnt-activate"}, command...)
}

// RunPrepared executes a prepared plan with caller-owned IO streams.
//   - The read locks on LockPaths are taken while Apptainer starts, since both wait on the file system.
//   - A lock that cannot be taken stops the container, and its error is the one returned.
func RunPrepared(ctx context.Context, plan *Plan, ioStreams IO) error {
	defer plan.Close()

	opts := *plan.ExecOptions
	opts.Stdin = ioStreams.Stdin
	opts.Stdout = ioStreams.Stdout
	opts.Stderr = ioStreams.Stderr

	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	locked := make(chan error, 1)
	go func() {
		locks, err := lockReadOnly(plan.LockPaths)
		plan.locks = locks
		if err != nil {
			cancel(err)
		}
		locked <- err
	}()

	runErr := apptainer.Exec(runCtx, plan.Options.BaseImage, plan.Options.Command, &opts)
	if err := <-locked; err != nil {
		return err
	}
	return runErr
}

// lockReadOnly takes a shared lock on each path. On a failure it releases the locks it took and returns that path's error.
func lockReadOnly(paths []string) ([]*image.Lock, error) {
	locks := make([]*image.Lock, 0, len(paths))
	for _, path := range paths {
		lock, err := image.AcquireLock(path, false)
		if err != nil {
			for _, l := range locks {
				l.Close()
			}
			return nil, err
		}
		locks = append(locks, lock)
	}
	return locks, nil
}

// Run executes a command inside a configured Apptainer container. It is silent by default;
// callers that want terminal or web output must pass explicit IO writers.
func Run(ctx context.Context, options Options, ioStreams IO) error {
	_, err := RunWithBin(ctx, options, ioStreams)
	return err
}

// RunWithBin is Run that also returns the apptainer the command ran under, once it was resolved.
func RunWithBin(ctx context.Context, options Options, ioStreams IO) (apptainer.Bin, error) {
	plan, err := Prepare(ctx, options)
	if err != nil {
		return apptainer.Bin{}, err
	}
	return plan.Bin, RunPrepared(ctx, plan, ioStreams)
}

// envNames returns the variable names of KEY=VALUE entries, so a log line never holds a value.
func envNames(entries []string) []string {
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i], _, _ = strings.Cut(entry, "=")
	}
	return names
}
