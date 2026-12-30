// Package helper runs the lifecycle of a helper service job: resolve params,
// check or create overlays, submit to a scheduler or run headless, and read back
// the state files the job writes.
package helper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/image/ext3"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/procgroup"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/runtime/hostrun"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/jobrequest"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// RunOptions holds all resolved options for running a helper.
type RunOptions struct {
	ScriptPath string
	ScriptName string
	// Resources holds user-specified resource values (nil = use script/config defaults).
	Resources *scheduler.ResourceSpec
	// EnvChange is what the job does to EnvImg before the helper starts, or nil. History leaves it out, so a rerun does not repeat it.
	EnvChange *EnvChange
	// Container options
	EnvImg   string   // writable overlay (.img)
	Overlays []string // additional read-only overlays
	Slots    []string // #SLOT: bindings, written SLOT=OVERLAY
	CWD      string   // working directory inside job
	// NoProject skips resolving CWD's required overlays through a project's
	// lock even when CWD stands inside one, falling back to the ordinary
	// on-disk check and auto-install unconditionally.
	NoProject bool
	// NoSubmit runs this one on the current machine, also when there is a scheduler.
	//   - It leaves the process-wide scheduler setting alone, so other requests to the server keep theirs.
	NoSubmit bool
	// Partition to submit under (empty falls back to scheduler.Partition(); ignored when headless)
	Partition string
	// Account to submit under (empty falls back to scheduler.Account(); ignored when headless)
	Account string
	// ExcludeNodes the job must not run on. Nil falls back to scheduler.exclude_nodes; an empty list clears it. Ignored when headless.
	ExcludeNodes []string
	// ExtraBinds are the #BIND: lines, as written. The job script fills in their variables.
	ExtraBinds []string
	// Params are the #PARAM: values given, by name: by --param, the form, the saved config or a reused run.
	Params map[string]string
}

func detectScheduler(noSubmit bool) (scheduler.Client, error) {
	if noSubmit || !scheduler.Enabled() {
		if !noSubmit && !config.IsInsideContainer() {
			scheduler.WarnUnusable()
		}
		return nil, scheduler.ErrSchedulerNotFound
	}
	if sched := scheduler.ActiveScheduler(); sched != nil {
		if sched.Kind().InsideJob() {
			return nil, scheduler.ErrSchedulerNotFound
		}
		return sched, nil
	}
	sched, err := scheduler.Find()
	if err != nil {
		return nil, scheduler.ErrSchedulerNotFound
	}
	if sched.Kind().InsideJob() {
		return nil, scheduler.ErrSchedulerNotFound
	}
	return sched, nil
}

// FormatGpuSpec formats a ResourceSpec's GPU field as a string scheduler.ParseGPU reads back.
//   - A type of "" or "gpu" means any GPU, so only the count is written.
//   - Returns "" when no GPU is set.
func FormatGpuSpec(spec *scheduler.ResourceSpec) string {
	if spec == nil || spec.Gpu == nil {
		return ""
	}
	switch {
	case spec.Gpu.Type == "" || spec.Gpu.Type == "gpu":
		return strconv.Itoa(spec.Gpu.Count)
	case spec.Gpu.Count > 1:
		return fmt.Sprintf("%s:%d", spec.Gpu.Type, spec.Gpu.Count)
	}
	return spec.Gpu.Type
}

// ResolveHelperSpec returns the effective ResourceSpec of a helper, its resource headers over the scheduler defaults.
//   - Used for display and prompts. A value not set is left zero.
func ResolveHelperSpec(h helperscript.Header) *scheduler.ResourceSpec {
	return resolveSpec(h.Resources, nil)
}

// resolveSpec merges resources with priority: scheduler defaults < the helper's resource headers < overrides.
func resolveSpec(resources jobrequest.Resources, overrides *scheduler.ResourceSpec) *scheduler.ResourceSpec {
	base := scheduler.DefaultSpec()
	r := scheduler.PlainResources(resources)
	base.Override(&scheduler.ResourceSpec{CpusPerTask: r.CpusPerTask, MemPerNodeMB: r.MemPerNodeMB, Time: r.Time, Gpu: r.Gpu})
	base.Override(overrides)
	return &base
}

// checkRoot fails a launch whose container root is missing, so the error
// surfaces here rather than in the job log on a compute node. The node's exec
// takes the root from the project cwd stands in, else the default. With noProject it is the default.
func checkRoot(ctx context.Context, cwd string, noProject bool) error {
	var standing *project.Standing
	if !noProject {
		var err error
		if standing, err = project.StandingAt(cwd); err != nil {
			return err
		}
	}
	if standing != nil {
		root, err := standing.Base(ctx)
		if err != nil {
			return err
		}
		if root != "" {
			return nil
		}
	}
	_, err := config.GetBaseImage()
	return err
}

// stopGraceSecs is how long the container gets to exit after the wrapper is
// told to stop, so a writable image is unmounted before anything is killed.
// It sits inside the scheduler's own TERM-to-KILL delay.
const stopGraceSecs = 30

// buildCondatainerCmd builds the `condatainer exec` line the wrapper runs on the compute node.
//   - Order: --stop-grace, --launch-kind, the overlays, -w, --load-gpu, the #BIND: lines, --pwd, then the script.
//   - It uses `exec`, not `e`, so nothing is autoloaded.
//   - The script runs through its own shebang.
//   - A GPU request in spec forces --load-gpu, even with autoload_gpu off.
func buildCondatainerCmd(opts RunOptions, spec *scheduler.ResourceSpec) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("could not locate condatainer binary: %w", err)
	}

	var parts []string
	parts = append(parts, utils.ShellWord(exe), "exec", "--stop-grace", strconv.Itoa(stopGraceSecs), "--launch-kind", hostrun.KindHelper)

	// exec otherwise follows the project at the job's directory, which could give the helper a root the launch asked to ignore.
	if opts.NoProject {
		parts = append(parts, "--no-project")
	}

	// Named read-only overlays (SquashFS) — code-server, igv, etc.
	for _, ol := range opts.Overlays {
		parts = append(parts, "-o", utils.ShellWord(ol))
	}

	// Env overlay: -w only for a writable .img, not a read-only snapshot .sqf.
	if opts.EnvImg != "" {
		parts = append(parts, "-o", utils.ShellWord(opts.EnvImg))
		if utils.IsImg(opts.EnvImg) {
			parts = append(parts, "-w")
		}
	}

	// Script declared a GPU requirement: force detection past autoload_gpu:false.
	if spec != nil && spec.Gpu != nil && spec.Gpu.Count > 0 {
		parts = append(parts, "--load-gpu")
	}

	// The #BIND: lines. The wrapper's shell fills in each $VAR, e.g. $CNT_HELPER_STATE_DIR or $HOME, on the node.
	for _, b := range opts.ExtraBinds {
		parts = append(parts, "--bind", shellQuoteVars(b))
	}

	// Working directory inside container — passed through to apptainer as --flag=value.
	if opts.CWD != "" {
		parts = append(parts, "--pwd="+utils.ShellWord(opts.CWD))
	}

	// The copy in the state dir runs through the interpreter its first line names, as the kernel would run it.
	script, err := os.ReadFile(opts.ScriptPath)
	if err != nil {
		return "", err
	}
	interpreter, argument, err := notation.ShebangCommand(script)
	if err != nil {
		return "", fmt.Errorf("%s: %w", opts.ScriptPath, err)
	}
	parts = append(parts, utils.ShellWord(interpreter))
	if argument != "" {
		parts = append(parts, utils.ShellWord(argument))
	}
	parts = append(parts, `"$CNT_HELPER_STATE_DIR/`+copiedScriptName+`"`)
	return strings.Join(parts, " "), nil
}

// FolderEnv is the environment overlay a helper started in cwd loads: the one ResolveEnvOverlayInDir finds, else the env.sqf the project there pins.
//   - A pinned one that is missing is returned, so the launch restores or refuses it.
func FolderEnv(ctx context.Context, envImg, cwd string, noProject bool) (string, error) {
	found := ResolveEnvOverlayInDir(envImg, cwd)
	if found != "" || noProject || envImg != "" && envImg != "env.img" {
		return found, nil
	}
	standing, err := project.StandingAt(cwd)
	if err != nil || standing == nil {
		return "", err
	}
	img := filepath.Join(utils.ResolveWD(cwd), meta.EnvName+".img")
	resolution, err := standing.ResolveSnapshot(ctx, img)
	if err != nil || resolution == nil {
		return "", err
	}
	return container.SnapshotPath(img), nil
}

// ResolveEnvOverlayInDir resolves the project's environment overlay in cwd.
// See container.ResolveEnvOverlay, which this delegates to so
// internal/project can share the same resolution without importing this
// package (which itself imports internal/project).
func ResolveEnvOverlayInDir(envImg, cwd string) string {
	return container.ResolveEnvOverlay(envImg, cwd)
}

// FindEnvSnapshot looks in cwd for an env-typed .sqf. See
// container.FindEnvSnapshot.
func FindEnvSnapshot(cwd string) string {
	return container.FindEnvSnapshot(cwd)
}

// checkOverlayIntegrity checks the given image file before a helper writes to it, and says when it was repaired.
func checkOverlayIntegrity(ctx context.Context, imgPath string) error {
	name := filepath.Base(imgPath)
	log := logging.FromContext(ctx)
	log.Info("Checking " + name)
	repaired, err := ext3.CheckIntegrity(ctx, imgPath, false)
	if repaired {
		log.Info(fmt.Sprintf("Found errors in %s and repaired them", name), "kind", "success")
	}
	return err
}

// buildName is the module `condatainer create` builds for a missing #DEP: declaration.
//   - One with a range or a type= builds the newest release a source or conda offers for it, a bare name under distro.
//   - Any other is built as declared, as `create` resolves a name.
func buildName(ctx context.Context, distro, decl string) (string, error) {
	dep, err := module.ParseDep(decl)
	if err != nil || !dep.Ranged() && dep.Type == "" {
		return decl, nil
	}
	return build.OfferedRelease(ctx, distro, decl)
}

// createArgs is the command line that builds names for a launch, which carries --no-project when the launch does.
func createArgs(names []string, noProject bool) []string {
	args := []string{"create"}
	if noProject {
		args = append(args, "--no-project")
	}
	return append(args, names...)
}

// installedOverlays resolves each #DEP: declaration against what is installed and builds nothing.
//   - It returns one path per declaration, in order. One that nothing installed answers has an empty path.
//   - A name that resolved to another is noted.
func installedOverlays(ctx context.Context, decls []string, distro string) ([]string, error) {
	mounts, err := project.ResolveInstalled(ctx, decls, distro)
	if err != nil {
		return nil, err
	}
	logger := logging.FromContext(ctx)
	paths := make([]string, len(decls))
	for i, mount := range mounts {
		paths[i] = mount.Path
		written, _, _ := strings.Cut(decls[i], " type=")
		if mount.Name != "" && mount.Name != written && mount.Name != module.Normalize(written) {
			logger.Info(fmt.Sprintf("%s -> %s", decls[i], mount.Name), "kind", "note")
		}
	}
	return paths, nil
}

// checkAndInstallNamedOverlays makes sure each #DEP: declaration has an overlay and returns the resolved absolute paths, in order.
//   - A declaration is first resolved against what is installed, with no network call.
//   - Only one nothing installed answers is built, by one `condatainer create` of the release buildName names.
//   - `create` also reports a name nothing could satisfy before any build starts.
//   - distro is what a bare name expands under. `create` runs at cwd and ignores the project with noProject, so it expands a name under the same distro. No prompt is shown.
func checkAndInstallNamedOverlays(ctx context.Context, decls []string, distro, cwd string, noProject bool) ([]string, error) {
	logger := logging.FromContext(ctx)
	paths, err := installedOverlays(ctx, decls, distro)
	if err != nil {
		return nil, err
	}
	var missing []int
	for i, path := range paths {
		if path == "" {
			missing = append(missing, i)
		}
	}
	if len(missing) == 0 {
		return paths, nil
	}

	names := make([]string, len(missing))
	for n, i := range missing {
		if names[n], err = buildName(ctx, distro, decls[i]); err != nil {
			return nil, fmt.Errorf("%s: %w", decls[i], err)
		}
	}
	logger.Info("Required overlays not found, building now", "overlays", strings.Join(names, " "))
	if err := runSelf(ctx, cwd, createArgs(names, noProject)); err != nil {
		if jobsSubmitted(err) {
			return nil, fmt.Errorf("%s submitted: %s; run the helper again once built",
				utils.Count(len(names), "overlay build"), strings.Join(names, ", "))
		}
		return nil, fmt.Errorf("condatainer create %s failed: %w", strings.Join(names, " "), err)
	}
	built, err := project.ResolveInstalled(ctx, names, distro)
	if err != nil {
		return nil, err
	}
	var stillMissing []string
	for n, i := range missing {
		if built[n].Path == "" {
			stillMissing = append(stillMissing, names[n])
			continue
		}
		paths[i] = built[n].Path
	}
	if len(stillMissing) > 0 {
		return nil, fmt.Errorf("not found after the build: %s", strings.Join(stillMissing, ", "))
	}
	return paths, nil
}

// restoreArgs is the command line that restores pins of the project at root.
func restoreArgs(root string, pins []string) []string {
	return append([]string{"project", "restore", "--project", root, "--"}, pins...)
}

// runRestore restores pins of the project at root with one `condatainer project restore`, run at cwd.
func runRestore(ctx context.Context, root, cwd string, pins []string) error {
	err := runSelf(ctx, cwd, restoreArgs(root, pins))
	switch {
	case err == nil:
		return nil
	case jobsSubmitted(err):
		return errors.New("restore submitted; run the helper again when it finishes")
	}
	return fmt.Errorf("condatainer project restore failed: %w", err)
}

// selfStopGrace is how long this program run by runSelf has to stop the build it is in.
const selfStopGrace = procgroup.StepGrace + 5*time.Second

// runSelf runs this program with args at cwd, with no input, its output going where this launch logs.
//   - When ctx ends it is told to stop, so it stops its own builds.
//   - After it succeeds, the installed overlays are read again.
func runSelf(ctx context.Context, cwd string, args []string) error {
	cmd := exec.CommandContext(ctx, utils.SelfPath(), args...)
	if utils.DirExists(cwd) {
		cmd.Dir = cwd
	}
	cmdOut := logging.WriterFromCtx(ctx)
	if cmdOut == nil {
		cmdOut = os.Stdout
	}
	cmd.Stdout = cmdOut
	cmd.Stderr = cmdOut
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = selfStopGrace
	if err := cmd.Run(); err != nil {
		return err
	}
	container.InvalidateInstalledOverlaysCache()
	return nil
}

// jobsSubmitted reports that the command left its work to scheduler jobs.
func jobsSubmitted(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == config.ExitCodeJobsSubmitted
}

// checkPackages checks each #ENV_PACKAGE: package against envImg's conda environment, and returns *ErrMissingPackages, with every package and its status, when one is missing or outside its range.
//   - A package is found by name. Its version is checked only against min= and max=.
//   - It reads the image and its paired snapshot, without launching a container. No package or no envImg returns nil.
func checkPackages(pkgs []helperscript.Package, envImg string) error {
	if len(pkgs) == 0 || envImg == "" {
		return nil
	}
	installed, err := container.PairedPackages(envImg)
	if err != nil {
		return fmt.Errorf("reading conda packages from %s: %w", envImg, err)
	}
	if installed == nil {
		return fmt.Errorf("no conda environment found in %s", envImg)
	}
	statuses := PackageStatuses(pkgs, installed)
	if slices.ContainsFunc(statuses, func(st PackageStatus) bool { return st.State != PackageOK }) {
		return &ErrMissingPackages{EnvImg: envImg, Statuses: statuses}
	}
	return nil
}

// PackageStatuses checks each package against the installed versions, by name, in the order written.
func PackageStatuses(pkgs []helperscript.Package, installed map[string]string) []PackageStatus {
	out := make([]PackageStatus, len(pkgs))
	for i, p := range pkgs {
		version, ok := installed[p.Name]
		st := PackageStatus{Package: p, Installed: version, State: PackageOK}
		switch {
		case !ok:
			st.State = PackageAbsent
		case !p.Admits(version):
			st.State = PackageOutside
		}
		out[i] = st
	}
	return out
}

// PackageRange is a package's range as written: "min=3", "max=4" or "min=3 max=4".
func PackageRange(p helperscript.Package) string {
	var parts []string
	if p.Min != "" {
		parts = append(parts, "min="+p.Min)
	}
	if p.Max != "" {
		parts = append(parts, "max="+p.Max)
	}
	return strings.Join(parts, " ")
}

// buildHelperCommandBody builds the bash body WriteJobScript places between its header and footer.
//   - It sets the helper identity variables, redirects output into the state dir, picks a free port, runs the container command and writes the done file.
//   - exe is this program's path. The script calls it by that path, since a job's PATH may lack condatainer or hold another version.
//   - steps run in order before the container. One that fails or is stopped ends the run with its exit code.
//   - The final `(exit $_cnt_exit)` carries the container's exit code to the `_EXIT_CODE=$?` line WriteJobScript appends.
func buildHelperCommandBody(exe, id, name, cwd, stateDir string, walltime time.Duration,
	params map[string]string, sched scheduler.Client, containerCmd string, binds []string, bindAll bool, urlMode string, steps ...string) string {

	jobIDExpr := "$$" // headless: shell PID
	if sched != nil {
		jobIDExpr = sched.Kind().JobIDExpr
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "_cnt_bin=%s\n", utils.ShellWord(exe))

	// Helper identity — ID and state dir are fixed at submission time on the login
	// node, so the compute node never needs to derive them from scheduler env vars.
	fmt.Fprintf(&sb, "export CNT_HELPER_ID=%s\n", utils.ShellWord(id))
	fmt.Fprintf(&sb, "export CNT_HELPER_NAME=%s\n", utils.ShellWord(name))
	fmt.Fprintf(&sb, "export CNT_HELPER_JOB_ID=\"%s\"\n", jobIDExpr) // the server reads it as the job ID when none is passed
	fmt.Fprintf(&sb, "export CNT_HELPER_STATE_DIR=%s\n", utils.ShellWord(stateDir))
	fmt.Fprintf(&sb, "export CNT_HELPER_CWD=%s\n", utils.ShellWord(cwd))
	fmt.Fprintf(&sb, "export CNT_HELPER_WALLTIME_SECS=%d\n", int64(walltime.Seconds()))
	// The prefix of a path run. A subdomain run is at the root, so it has none.
	if PathURLMode(urlMode) {
		fmt.Fprintf(&sb, "export CNT_HELPER_BASE_PATH=%s\n", utils.ShellWord(BasePath(id)))
	}
	// SCRATCH is not exported: it would leak into nested condatainer calls, where it
	// selects a data layer. Helper scripts use "${SCRATCH:-$HOME}" themselves.

	// CNT_HELPER_TMPDIR: per-job node-local scratch dir. Unix sockets (dbus, X11, PulseAudio,
	// rserver RPC) require local storage and do not work over NFS.
	// It is $CNT_HELPER_ID under cnt-$USER, which is under the scheduler's node-local dir when
	// one is set, else /tmp. For headless: resolved at generation time.
	// The directory is created here; cleanup is handled by the wrapper trap below.
	if sched == nil {
		// Headless: generated and executed on the same login node, so resolve at generation time.
		parent := config.GetTmpDir()
		sb.WriteString(privateParentScript(utils.ShellWord(parent)))
		fmt.Fprintf(&sb, "export CNT_HELPER_TMPDIR=%s\n", utils.ShellWord(filepath.Join(parent, id)))
	} else {
		base := "/tmp"
		if v := sched.Kind().TmpDirVar(); v != "" {
			base = "${" + v + ":-/tmp}"
		}
		sb.WriteString(privateParentScript(`"` + base + `/cnt-${USER:-condatainer}"`))
		sb.WriteString(`export CNT_HELPER_TMPDIR="$_cnt_tmp_parent/${CNT_HELPER_ID}"` + "\n")
	}
	fmt.Fprintln(&sb, `mkdir -p "$CNT_HELPER_TMPDIR"`)

	// #PARAM: values, by the variable each exports, in a fixed order.
	for _, k := range slices.Sorted(maps.Keys(params)) {
		fmt.Fprintf(&sb, "export %s=%s\n", k, utils.ShellWord(params[k]))
	}

	// State dir is pre-created on the login node; redirect all output there.
	fmt.Fprintln(&sb)
	fmt.Fprintln(&sb, `exec >> "$CNT_HELPER_STATE_DIR/job.log" 2>&1`)
	fmt.Fprintln(&sb)

	// The node is recorded before anything else runs, so a job that fails during setup still
	// shows where it ran. Headless, a child process also holds the lock file for as long as
	// this wrapper lives, so the wrapper's liveness is visible from every host.
	if sched == nil {
		fmt.Fprintln(&sb, `"$_cnt_bin" _helper hold "$CNT_HELPER_STATE_DIR/lock" $$ &`)
		fmt.Fprintln(&sb, `"$_cnt_bin" _helper started`)
	} else {
		fmt.Fprintf(&sb, "\"$_cnt_bin\" _helper started --node \"%s\"\n", sched.Kind().NodeNameExpr)
	}

	// Free port (resolved on the compute node, not the login node)
	fmt.Fprintln(&sb, `export CNT_HELPER_PORT=$("$_cnt_bin" _helper pick-port)`)

	// Bind address: 0.0.0.0 only for helper.connect=direct.
	if bindAll {
		fmt.Fprintln(&sb, `export CNT_HELPER_BIND_ADDR=0.0.0.0`)
		fmt.Fprintln(&sb, `export CNT_HELPER_BIND_ALL=1`)
	} else {
		fmt.Fprintln(&sb, `export CNT_HELPER_BIND_ADDR=127.0.0.1`)
	}
	fmt.Fprintln(&sb)

	// Until the container is running there is nothing to forward to: record done
	// and clean up, so a stop during setup still leaves a finished helper.
	// CNT_HELPER_TMPDIR is always cleaned up: headless uses rm -rf on the resolved path;
	// scheduler uses the shell variable so it works for both the scheduler-assigned dir
	// and the /tmp fallback (scheduler-assigned dirs being wiped twice is harmless).
	cleanupTrap := `"$_cnt_bin" _helper done --exit-code 130`
	if sched == nil {
		parentDir := config.GetTmpDir()
		jobTmpDir := filepath.Join(parentDir, id)
		cleanupTrap += `; kill -KILL -$_cnt_watchdog_pid 2>/dev/null`
		cleanupTrap += fmt.Sprintf(`; rm -rf %s; rmdir %s 2>/dev/null || true`,
			utils.ShellWord(jobTmpDir), utils.ShellWord(parentDir))
	} else {
		cleanupTrap += `; rm -rf "$CNT_HELPER_TMPDIR"`
	}
	fmt.Fprintf(&sb, "trap '%s; exit 130' TERM INT\n", cleanupTrap)

	// Headless walltime watchdog: background subshell that ignores TERM/INT so it
	// survives the group SIGTERM it sends, then SIGKILLs after a 2-minute grace period.
	// set -m puts it in its OWN process group so it can be torn down with a group kill
	// (kill -KILL -$_cnt_watchdog_pid) that also reaps its sleep child; disown then
	// drops it from the job table so bash prints no "Killed" notice into job.log.
	if sched == nil {
		fmt.Fprintln(&sb, `_cnt_main_pid=$$`)
		fmt.Fprintln(&sb, `set -m`)
		fmt.Fprintf(&sb,
			"( trap '' TERM INT; sleep %d; kill -TERM -$_cnt_main_pid 2>/dev/null; sleep 120; kill -KILL -$_cnt_main_pid 2>/dev/null ) &\n",
			int64(walltime.Seconds()))
		fmt.Fprintln(&sb, `_cnt_watchdog_pid=$!`)
		fmt.Fprintln(&sb, `disown`)
		fmt.Fprintln(&sb, `set +m`)
	}
	fmt.Fprintln(&sb)

	// cd to CWD before invoking condatainer so relative overlay paths resolve correctly.
	if cwd != "" {
		fmt.Fprintf(&sb, "cd %s\n", utils.ShellWord(cwd))
	}

	for _, line := range bindDirLines(binds) {
		fmt.Fprintln(&sb, line)
	}

	// Each command runs in the background and is waited on: bash defers a trap
	// while a foreground command runs, so a scheduler's SIGTERM would never
	// reach it. The trap forwards TERM to the command and the loop keeps waiting,
	// so it exits (and a container unmounts its images) before the wrapper does.
	// The trap is armed before the first one, and a TERM that lands before a
	// command has a pid is forwarded right after it starts.
	fmt.Fprintln(&sb, `_cnt_child=`)
	fmt.Fprintln(&sb, `_cnt_stopped=0`)
	fmt.Fprintln(&sb, `trap '_cnt_stopped=1; [ -n "$_cnt_child" ] && kill -TERM $_cnt_child 2>/dev/null' TERM INT`)
	fmt.Fprintln(&sb, `_cnt_run() {`)
	fmt.Fprintln(&sb, `  [ $_cnt_stopped = 1 ] && return 130`)
	fmt.Fprintln(&sb, `  "$@" &`)
	fmt.Fprintln(&sb, `  _cnt_child=$!`)
	fmt.Fprintln(&sb, `  [ $_cnt_stopped = 1 ] && kill -TERM $_cnt_child 2>/dev/null`)
	fmt.Fprintln(&sb, `  while :; do`)
	fmt.Fprintln(&sb, `    wait $_cnt_child`)
	fmt.Fprintln(&sb, `    _cnt_status=$?`)
	fmt.Fprintln(&sb, `    kill -0 $_cnt_child 2>/dev/null || break`)
	fmt.Fprintln(&sb, `  done`)
	fmt.Fprintln(&sb, `  [ $_cnt_stopped = 1 ] && return 130`)
	fmt.Fprintln(&sb, `  return $_cnt_status`)
	fmt.Fprintln(&sb, `}`)
	for _, step := range steps {
		fmt.Fprintf(&sb, "_cnt_run %s && \\\n", step)
	}
	fmt.Fprintf(&sb, "_cnt_run %s\n", containerCmd)
	fmt.Fprintln(&sb, `_cnt_exit=$?`)
	fmt.Fprintln(&sb)

	// Disarm the trap, kill the watchdog, then record done with the exit code.
	fmt.Fprintln(&sb, `trap - TERM INT`)
	if sched == nil {
		fmt.Fprintln(&sb, `kill -KILL -$_cnt_watchdog_pid 2>/dev/null`)
	}
	fmt.Fprintln(&sb, `"$_cnt_bin" _helper done --exit-code $_cnt_exit`)
	if sched == nil {
		parentDir := config.GetTmpDir()
		jobTmpDir := filepath.Join(parentDir, id)
		fmt.Fprintf(&sb, "rm -rf %s\n", utils.ShellWord(jobTmpDir))
		fmt.Fprintf(&sb, "rmdir %s 2>/dev/null || true\n", utils.ShellWord(parentDir))
	} else {
		fmt.Fprintln(&sb, `rm -rf "$CNT_HELPER_TMPDIR"`)
	}
	fmt.Fprintln(&sb, `(exit $_cnt_exit)`)

	return sb.String()
}

// privateParentScript is the script lines that leave _cnt_tmp_parent a directory of the user's with mode 0700.
//   - parent is a shell word.
//   - A link, a file or a directory of another user stops the script.
func privateParentScript(parent string) string {
	return "_cnt_tmp_parent=" + parent + "\n" +
		"mkdir -p -m 700 \"$_cnt_tmp_parent\"\n" +
		"if [ ! -d \"$_cnt_tmp_parent\" ] || [ -L \"$_cnt_tmp_parent\" ] || [ ! -O \"$_cnt_tmp_parent\" ]; then\n" +
		"  echo \"$_cnt_tmp_parent is not a directory of yours\" >&2\n" +
		"  exit 1\n" +
		"fi\n" +
		"chmod 700 \"$_cnt_tmp_parent\"\n"
}

// pruneStaleTmpdirs removes leftover /tmp/cnt-$USER/{id} dirs for helpers that history marks as finished.
//   - Handles SIGKILL leaks where the bash wrapper's trap never fired.
//   - Called in a goroutine — errors are ignored.
func pruneStaleTmpdirs() {
	parentDir := config.GetTmpDir()
	entries, err := os.ReadDir(parentDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		id := e.Name()
		run := HistoryEntryForID(id)
		if run != nil && !isActiveStatus(run.Status) {
			os.RemoveAll(filepath.Join(parentDir, id))
		}
	}
	os.Remove(parentDir) // no-op if other dirs remain
}

// newHelperID returns a stable, human-readable helper run ID of the form "{name}-YYYYMMDD-HHMMSS".
//   - The timestamp is fixed at call time on the login node so the ID (and its state directory) are known before job submission.
//   - Collision within the same second is prevented by probing the state dir: if it already exists a "-2", "-3", … suffix is appended.
func newHelperID(name string) string {
	base := name + "-" + time.Now().Format("20060102-150405")
	if makeStateDir(base) {
		return base
	}
	for i := 2; i <= 99; i++ {
		if candidate := fmt.Sprintf("%s-%d", base, i); makeStateDir(candidate) {
			return candidate
		}
	}
	return base // fallback: extremely unlikely to reach here
}

// makeStateDir creates the state directory of a run with mode 0700 and reports whether it is new.
//   - The events file and the job log are created empty in it.
//   - A file the job creates later would stay unseen on this host for the lookup cache time of an NFS client.
func makeStateDir(id string) bool {
	dir := config.GetHelperStateDir(id)
	if err := utils.MkdirAllShared(filepath.Dir(dir)); err != nil {
		return false
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return false
	}
	for _, path := range []string{EventsFilePath(id), JobLogFilePath(id)} {
		if f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, utils.PermPrivate); err == nil {
			f.Close()
		}
	}
	return true
}

// buildHelperScriptSpecs constructs a ScriptSpecs for use with WriteJobScript.
// Stdout and Stderr are /dev/null because the command body uses `exec >>` to
// redirect output to the per-ID state dir; the scheduler-level log is unused.
// account/partition fall back to scheduler.Account()/.Partition when empty —
// there is no script-header tier for either (unlike cpu/mem/time/gpu), since a script
// author has no way to know a user's cluster account.
func buildHelperScriptSpecs(name, cwd, account, partition string, excludeNodes []string, spec *scheduler.ResourceSpec) *scheduler.ScriptSpecs {
	if account == "" {
		account = scheduler.Account()
	}
	if partition == "" {
		partition = scheduler.Partition()
	}
	ss := &scheduler.ScriptSpecs{
		Spec: spec,
		Control: scheduler.RuntimeConfig{
			JobName:      "cnt-h-" + name,
			WorkDir:      cwd,
			Stdout:       "/dev/null",
			Stderr:       "/dev/null",
			Account:      account,
			Partition:    partition,
			ExcludeNodes: excludeNodes,
		},
		HasDirectives: spec != nil,
	}
	if scheduler.ProxyPerJob(scheduler.ProxyHelper) {
		ss.ProxyVia = scheduler.LoginNode()
	}
	return ss
}

// copiedScriptName is the helper script's name in the run's state dir.
const copiedScriptName = "script"

// wrapperName is the name of a headless run's job script in the run's state dir.
const wrapperName = "job.sh"

// copyScript copies the helper script into the state dir, so the run uses the script as it was submitted.
//   - The script must start with an allowed interpreter line.
//   - The copy is not made executable: the interpreter reads it.
func copyScript(scriptPath, stateDir string) error {
	data, err := os.ReadFile(scriptPath)
	if err != nil {
		return err
	}
	if err := notation.CheckShebang(data); err != nil {
		return fmt.Errorf("%s: %w", scriptPath, err)
	}
	dest := filepath.Join(stateDir, copiedScriptName)
	return os.WriteFile(dest, data, utils.PermFile)
}

// generateWrapper writes the job script into the run's state dir and returns its path for Submit.
//   - Script, logs and state files sit together, and the state dir is permanent.
//   - Headless (sched == nil) writes job.sh directly, exporting the spec's resource variables as a scheduler job script does.
//   - Otherwise it delegates to scheduler.WriteJobScript with the state dir as output dir.
func generateWrapper(id, name, cwd, scriptPath, stateDir, account, partition string, excludeNodes []string, walltime time.Duration,
	params map[string]string, spec *scheduler.ResourceSpec, sched scheduler.Client,
	containerCmd string, binds []string, urlMode string, steps ...string) (string, error) {

	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("could not locate condatainer binary: %w", err)
	}
	body := buildHelperCommandBody(exe, id, name, cwd, stateDir, walltime, params, sched, containerCmd, binds, Connect() == ConnectDirect, urlMode, steps...)

	if err := utils.EnsurePrivateDir(stateDir); err != nil {
		return "", fmt.Errorf("creating state dir: %w", err)
	}
	if err := copyScript(scriptPath, stateDir); err != nil {
		return "", fmt.Errorf("copying the helper script: %w", err)
	}

	// Headless: plain bash script in the state dir.
	if sched == nil {
		shPath := filepath.Join(stateDir, wrapperName)
		f, err := utils.CreateFileWritable(shPath)
		if err != nil {
			return "", err
		}
		fmt.Fprintln(f, "#!/bin/bash")
		if spec != nil {
			for _, kv := range scheduler.ResourceEnvVars(spec) {
				fmt.Fprintf(f, "export %s\n", kv)
			}
		}
		fmt.Fprint(f, body)
		f.Close()
		if err := utils.MakeExecutable(shPath); err != nil {
			return "", err
		}
		return shPath, nil
	}

	jobSpec := &scheduler.JobSpec{
		Name:        "cnt-h-" + name,
		Command:     body,
		HandlesStop: true,
		Specs:       buildHelperScriptSpecs(name, cwd, account, partition, excludeNodes, spec),
		KeepScript:  true,
	}

	scriptPath, err = scheduler.WriteJobScript(sched.Kind(), jobSpec, stateDir)
	if err != nil {
		return "", fmt.Errorf("creating job script: %w", err)
	}
	return scriptPath, nil
}

// shellQuoteVars quotes s as shell words in which only $NAME and ${NAME} expand, and one that is unset or empty fails the command.
// Any other character, a command substitution included, stays text.
func shellQuoteVars(s string) string {
	var sb strings.Builder
	literal := func(text string) {
		if text != "" {
			sb.WriteString(utils.ShellQuote(text))
		}
	}
	last := 0
	for _, ref := range mount.VarRefs(s) {
		literal(s[last:ref.Start])
		fmt.Fprintf(&sb, `"${%s:?}"`, ref.Name)
		last = ref.End
	}
	literal(s[last:])
	if sb.Len() == 0 {
		return "''"
	}
	return sb.String()
}

// bindDirLines are the job script lines that create the #BIND: host paths under the helper's state and temp directories.
//   - Any other host path is not created, and one that holds an unset or empty variable is not.
func bindDirLines(binds []string) []string {
	var lines []string
	for _, line := range binds {
		bind, err := mount.ParseVarBind(line)
		if err != nil {
			continue
		}
		refs := mount.VarRefs(bind.Host)
		if len(refs) == 0 || refs[0].Start != 0 || !strings.HasPrefix(bind.Host[refs[0].End:], "/") {
			continue
		}
		if name := refs[0].Name; name != "CNT_HELPER_STATE_DIR" && name != "CNT_HELPER_TMPDIR" {
			continue
		}
		mkdir := "mkdir -p " + shellQuoteVars(bind.Host)
		for _, ref := range refs[1:] {
			mkdir = `[ -n "${` + ref.Name + `-}" ] && ` + mkdir
		}
		lines = append(lines, mkdir)
	}
	return lines
}

// normalizeOverlayForHistory converts a resolved overlay path to a portable form for history, keeping any :ro/:rw suffix.
//   - A path directly inside an image directory becomes its name ("igv/2.19.7").
//   - Another absolute path becomes relative to cwd when shorter, else stays absolute.
//   - A non-absolute string is unchanged.
func normalizeOverlayForHistory(path, cwd string) string {
	if path == "" {
		return ""
	}
	suffix := ""
	p := path
	for _, s := range []string{":ro", ":rw"} {
		if strings.HasSuffix(p, s) {
			suffix = s
			p = p[:len(p)-len(s)]
			break
		}
	}
	if !filepath.IsAbs(p) {
		return path // already a logical name or relative path
	}
	// Internal: file lives directly inside one of the image search dirs.
	// Derive the logical name from the filename ("igv--2.19.7.sqf" → "igv/2.19.7").
	for _, dir := range config.GetImageSearchPaths() {
		rel, err := filepath.Rel(dir, p)
		if err != nil || strings.Contains(rel, string(filepath.Separator)) || strings.HasPrefix(rel, "..") {
			continue
		}
		name := strings.TrimSuffix(rel, filepath.Ext(rel))
		name = strings.ReplaceAll(name, "--", "/")
		return name + suffix
	}
	// External: store relative to cwd when the path stays nearby (no deep "../../").
	if cwd != "" {
		if rel, err := filepath.Rel(cwd, p); err == nil && !strings.HasPrefix(rel, "..") {
			return rel + suffix
		}
	}
	return path
}

// newHelperRun constructs a HelperRun with all resolved run parameters for history recording.
// userOverlays must be the user-supplied -o overlays only (not required overlays from metadata,
// which are re-derived at rerun time to avoid duplication).
// Overlay paths are normalized to logical names (internal) or CWD-relative paths (external)
// before storage so history entries are portable across installs.
func newHelperRun(id, name, jobID, cwd string, walltime time.Duration,
	opts RunOptions, userOverlays []string, spec *scheduler.ResourceSpec, params map[string]string, status, runner string) *HelperRun {
	normalizedOverlays := make([]string, len(userOverlays))
	for i, ol := range userOverlays {
		normalizedOverlays[i] = normalizeOverlayForHistory(ol, cwd)
	}
	run := &HelperRun{
		ID:           id,
		Name:         name,
		JobID:        jobID,
		Runner:       runner,
		CWD:          cwd,
		WalltimeSecs: int64(walltime.Seconds()),
		GPU:          FormatGpuSpec(spec),
		NoProject:    opts.NoProject,
		EnvOverlay:   normalizeOverlayForHistory(opts.EnvImg, cwd),
		Overlays:     normalizedOverlays,
		Params:       params,
		StartedAt:    time.Now(),
		Status:       status,
		Connect:      Connect(),
	}
	if runner != "local" {
		run.Account, run.Partition = opts.Account, opts.Partition
	}
	if spec != nil {
		run.CPU = spec.CpusPerTask
		if mb := spec.GetMemPerNodeMB(); mb > 0 {
			run.Mem = units.FormatSizeInput(mb)
		}
	}
	return run
}

// EnsureServer auto-starts the condatainer server if not running.
//   - Delegates to "condatainer server start" so the fork logic stays in one place.
//   - Prints the dashboard URL on first start.
func EnsureServer() {
	pidFile := config.GetServerPidFilePath()
	if pidFile == "" {
		return
	}
	if isServerAlive(pidFile) {
		return
	}

	exe, err := os.Executable()
	if err != nil {
		return
	}

	// "server start" handles port selection, log file, pipe readiness, and printing.
	cmd := exec.Command(exe, "server", "start")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		slog.Default().Debug("server auto-start failed", "err", err)
	}
}

func isServerAlive(pidFile string) bool {
	ss := readServerState(pidFile)
	return ss != nil && ss.Proc().RunsHere()
}

func readServerState(path string) *config.ServerState {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var ss config.ServerState
	if err := json.Unmarshal(data, &ss); err != nil {
		return nil
	}
	return &ss
}

// HistoryEntryForID returns the most recent JSONL record for the given helper ID.
func HistoryEntryForID(id string) *HelperRun {
	runs, _ := LoadHistory()
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].ID == id {
			return runs[i]
		}
	}
	return nil
}
