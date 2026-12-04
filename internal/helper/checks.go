package helper

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/utils"
)

// EnvStatus describes the state of an env overlay path for UI display.
// Returned by CheckEnv. Both CLI and server consume this directly.
//
// SizeMB and Snapshot describe the pair, not the .img alone: a thin .img on
// top of a multi-gigabyte snapshot would otherwise report a misleadingly
// small size, and there would be no way to tell which snapshot it continues
// from at all.
type EnvStatus struct {
	Path     string `json:"path"`
	Exists   bool   `json:"exists"`
	InUse    bool   `json:"in_use"`
	Writable bool   `json:"writable"`
	SizeMB   int64  `json:"size_mb,omitempty"`
	Snapshot string `json:"snapshot,omitempty"`
}

// ResolveEnv returns the env overlay path that the folder-based convention
// would auto-pick for the given cwd, or "" if none exists.
// Thin wrapper around ResolveEnvOverlayInDir for symmetry with CheckEnv.
func ResolveEnv(cwd string) string {
	return ResolveEnvOverlayInDir("", cwd)
}

// CheckEnvPin refuses a launch whose environment is not what the project at cwd pins.
//   - An env.sqf that is the environment, and the one under a writable .img, are held to their pins.
//   - An empty cwd is the process's own working directory.
func CheckEnvPin(ctx context.Context, cwd, envImg string, noProject bool) error {
	_, err := envPins(ctx, cwd, envImg, noProject)
	return err
}

// envPins is CheckEnvPin with what the project mounts for the env.sqf, nothing outside a project.
func envPins(ctx context.Context, cwd, envImg string, noProject bool) ([]project.Mount, error) {
	if envImg == "" || noProject {
		return nil, nil
	}
	cwd = utils.ResolveWD(cwd)
	standing, err := project.StandingAt(cwd)
	if err != nil || standing == nil {
		return nil, err
	}
	path := envImg
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	switch {
	case utils.IsImg(path):
		resolution, err := standing.ResolveSnapshot(ctx, path)
		if err != nil || resolution == nil {
			return nil, err
		}
		return resolution.Mounts, resolution.Refusal()
	case utils.IsSqf(path):
		return standing.ResolveNames(ctx, cwd, []string{path})
	}
	return nil, nil
}

// CheckOverlays refuses a launch with a -o overlay that the job would not find. It builds, pulls and restores nothing.
//   - Each value is read as `exec -o` reads it at cwd: through the lock of the project there, else against what is installed.
//   - A relative file is read from cwd. An empty cwd is the process's own working directory.
//   - noProject leaves the lock out.
func CheckOverlays(ctx context.Context, cwd string, values []string, noProject bool) error {
	var names []string
	for _, value := range values {
		if name := strings.TrimSuffix(strings.TrimSuffix(value, ":ro"), ":rw"); name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	cwd = utils.ResolveWD(cwd)
	var standing *project.Standing
	if !noProject {
		var err error
		if standing, err = project.StandingAt(cwd); err != nil {
			return err
		}
	}
	var mounts []project.Mount
	if standing != nil {
		var err error
		if mounts, err = standing.ResolveNames(ctx, cwd, names); err != nil {
			return err
		}
	} else {
		asked := slices.Clone(names)
		for i, name := range asked {
			if utils.IsOverlay(name) || utils.IsSif(name) {
				asked[i], _ = project.FindFile(name, "", cwd)
			}
		}
		var err error
		if mounts, err = project.ResolveInstalled(ctx, asked, config.ResolvedDefaultDistro()); err != nil {
			return err
		}
	}
	var missing []string
	for i, mount := range mounts {
		if mount.Path == "" {
			missing = append(missing, names[i])
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("-o overlay(s) not found: %s", strings.Join(missing, ", "))
	}
	return nil
}

// RestorePins restores what a launch needs that the project at its directory pins and this machine does not have.
//   - It covers the #DEP: lines, optional ones too, the bound slots, the environment overlay and the root.
//   - It runs one `condatainer project restore` for those pins, which gets no input. No version is picked and the lock stays as it is.
//   - A pin no restore can supply, such as a changed file, refuses before anything is restored.
//   - A restore that submits a job ends the launch. Nothing starts it afterwards.
//   - Outside a project, or with NoProject, it does nothing.
func RestorePins(ctx context.Context, h helperscript.Header, opts RunOptions) error {
	if opts.NoProject {
		return nil
	}
	cwd := utils.ResolveWD(opts.CWD)
	standing, err := project.StandingAt(cwd)
	if err != nil || standing == nil {
		return err
	}
	names := append(depDecls(h.Deps, false), depDecls(h.Deps, true)...)
	if len(h.Slots) > 0 || len(opts.Slots) > 0 {
		distro, pinned, err := slotContext(cwd, false)
		if err != nil {
			return err
		}
		bindings, err := mount.Bind(h.Slots, opts.Slots, distro, pinned)
		if err != nil {
			return err
		}
		for _, b := range bindings {
			if b.Bound() {
				names = append(names, b.Request())
			}
		}
	}
	pins, err := standing.Absent(ctx, cwd, names, opts.EnvImg)
	if err != nil || len(pins) == 0 {
		return err
	}
	logging.FromContext(ctx).Info("Pinned overlays are missing, restoring now", "pins", strings.Join(pins, " "))
	return runRestore(ctx, standing.Root, cwd, pins)
}

// CheckEnv inspects one overlay path: existence, lock status, type, size.
//   - An empty path returns the zero EnvStatus.
//   - The lock probe asks for what a mount would: exclusive for a writable .img, shared for a read-only .sqf.
//   - SizeMB and Snapshot come from container.PairedSize, read even when path does not exist.
//   - That tells "snapshot only" from "nothing here".
func CheckEnv(ctx context.Context, path string) (EnvStatus, error) {
	if path == "" {
		return EnvStatus{}, nil
	}
	st := EnvStatus{Path: path}
	isImg := utils.IsImg(path)

	if _, err := os.Stat(path); err == nil {
		st.Exists = true
		st.Writable = isImg
		if err := image.CheckAvailable(path, st.Writable); err != nil {
			st.InUse = true
		}
	} else if !os.IsNotExist(err) {
		return st, err
	}

	sizeBytes, snapshot := container.PairedSize(path)
	st.SizeMB = sizeBytes / (1024 * 1024)
	st.Snapshot = snapshot
	return st, nil
}

// MissingParams returns the required parameters supplied gives no value: none, or an empty one.
func MissingParams(params []helperscript.Param, supplied map[string]string) []helperscript.Param {
	var missing []helperscript.Param
	for _, p := range params {
		if p.Required() && supplied[p.Name] == "" {
			missing = append(missing, p)
		}
	}
	return missing
}

// Running returns the active HelperRun records for name (empty = any).
// Symmetric alias for RunningHelpers.
func Running(name string) ([]*HelperRun, error) {
	return RunningHelpers(name)
}

// SingletonBlocked reports whether the script's #SINGLETON: meta forbids a
// new launch given the running set.
func SingletonBlocked(h helperscript.Header, running []*HelperRun) bool {
	return h.Singleton && len(running) > 0
}

// CheckRequiredOverlays resolves the required #DEP: declarations and returns their absolute paths, in order.
//   - No dependency returns nil.
//   - In a project a declaration resolves as `exec -o` does. A pinned artifact absent here names `project restore`.
//   - Otherwise, or with noProject, one nothing installed answers is built with `condatainer create`.
//   - A helper never adds a pin.
func CheckRequiredOverlays(ctx context.Context, cwd string, names []string, noProject bool) ([]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	logger := logging.FromContext(ctx)
	if noProject {
		logger.Info("Checking required overlays")
		return checkAndInstallNamedOverlays(ctx, names, config.ResolvedDefaultDistro(), cwd, noProject)
	}
	standing, err := project.StandingAt(cwd)
	if err != nil {
		return nil, err
	}
	if standing == nil {
		logger.Info("Checking required overlays")
		return checkAndInstallNamedOverlays(ctx, names, config.ResolvedDefaultDistro(), cwd, noProject)
	}
	logger.Info("Checking required overlays", "project", standing.Root)
	mounts, err := standing.ResolveNames(ctx, cwd, names)
	if err != nil {
		return nil, err
	}
	var missing []string
	for i, mount := range mounts {
		if mount.Path == "" {
			missing = append(missing, names[i])
		} else {
			noteUnpinned(ctx, names[i], mount)
		}
	}
	built := map[string]string{}
	if len(missing) > 0 {
		paths, err := checkAndInstallNamedOverlays(ctx, missing, standing.DefaultDistro(), cwd, noProject)
		if err != nil {
			return nil, err
		}
		for i, name := range missing {
			built[name] = paths[i]
		}
	}
	out := make([]string, len(names))
	for i, mount := range mounts {
		out[i] = mount.Path
		if mount.Path == "" {
			out[i] = built[names[i]]
		}
	}
	return out, nil
}

// noteUnpinned says that a #DEP: of a helper in a project has no pin of its own, and what is mounted for it.
func noteUnpinned(ctx context.Context, declaration string, m project.Mount) {
	logger := logging.FromContext(ctx)
	switch {
	case m.Live || m.Borrowed:
		logger.Info(fmt.Sprintf("%s -> %s (not pinned)", declaration, m.Name), "kind", "note")
	case m.Unpinned && !utils.IsImg(m.Path):
		logger.Info(declaration+" (not pinned)", "kind", "note")
	}
}

// OptionalMount is one optional #DEP: line and what it resolved to.
type OptionalMount struct {
	Name string
	// Path is the overlay to mount. Empty when no installed overlay satisfies the name.
	Path string
}

// ResolveOptionalOverlays resolves each optional #DEP: declaration against what is installed.
//   - It never builds or pulls anything, and a declaration nothing installed answers is skipped, with an empty Path.
//   - In a project a declaration resolves as `exec -o` does, and a pinned artifact absent here names `project restore`.
//   - It returns one entry per declaration, in order.
func ResolveOptionalOverlays(ctx context.Context, cwd string, names []string, noProject bool) ([]OptionalMount, error) {
	if len(names) == 0 {
		return nil, nil
	}
	filled := names
	var standing *project.Standing
	if !noProject {
		var err error
		if standing, err = project.StandingAt(cwd); err != nil {
			return nil, err
		}
	}
	var paths []string
	if standing == nil {
		var err error
		if paths, err = installedOverlays(ctx, filled, config.ResolvedDefaultDistro()); err != nil {
			return nil, err
		}
	} else {
		mounts, err := standing.ResolveNames(ctx, cwd, filled)
		if err != nil {
			return nil, err
		}
		for i, m := range mounts {
			if m.Path != "" {
				noteUnpinned(ctx, filled[i], m)
			}
			paths = append(paths, m.Path)
		}
	}
	out := make([]OptionalMount, len(filled))
	for i, name := range filled {
		out[i] = OptionalMount{Name: name, Path: paths[i]}
	}
	return out, nil
}

// declaredOverlays lists the overlay files of the #DEP: and #SLOT: lines in the order the lines are written, so the last of a type is topmost.
//   - required holds one path per required line, and optional one entry per optional line, each in the order written.
//   - An optional line that no installed overlay answers leaves nothing in its place, and so does a slot left unbound or skipped.
func declaredOverlays(lines []mount.DepLine, required []string, optional []OptionalMount, slots []SlotMount) []string {
	var placed []mount.Placed
	r, o := 0, 0
	for _, l := range lines {
		if l.Optional {
			if o < len(optional) {
				placed = append(placed, mount.Placed{Line: l.Line, Path: optional[o].Path})
			}
			o++
			continue
		}
		if r < len(required) {
			placed = append(placed, mount.Placed{Line: l.Line, Path: required[r]})
		}
		r++
	}
	for _, s := range slots {
		placed = append(placed, mount.Placed{Line: s.Binding.Line, Path: s.Path})
	}
	return mount.InHeaderOrder(placed)
}

// CheckHelperPackages checks the #ENV_PACKAGE: packages against envImg's conda environment, so the server can check before it submits.
func CheckHelperPackages(pkgs []helperscript.Package, envImg string) error {
	return checkPackages(pkgs, envImg)
}

// ResolveResources merges a helper's resource headers with config defaults and explicit overrides.
//   - Pass a non-nil overrides to apply user-supplied resource values on top.
func ResolveResources(h helperscript.Header, overrides *scheduler.ResourceSpec) *scheduler.ResourceSpec {
	return resolveSpec(h.Resources, overrides)
}
