package cmd

import (
	"context"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/utils"
)

// standingProject reports the project the caller is standing in, or nil when
// there is none or --no-project was given.
func standingProject() (*project.Standing, error) {
	standing, err := standingProjectHere()
	if err != nil || standing == nil {
		return nil, err
	}
	announceProject(standing.Root)
	return standing, nil
}

// projectOverlays resolves `-o` arguments: through the lock of the project the caller is standing in, else against what is installed.
//   - `exec` and `e` share it.
//   - `--no-project` leaves the lock out, and so does standing outside the project.
func projectOverlays(ctx context.Context, overlays []string) ([]string, error) {
	if len(overlays) == 0 {
		return overlays, nil
	}
	standing, err := standingProject()
	if err != nil {
		return nil, err
	}
	return resolveOverlayValues(ctx, overlays, standing)
}

// holdPairedSnapshot holds the env.sqf under a writable .img that a run mounts to the standing project's lock.
//   - A changed or missing pinned one is refused. list prints what is mounted.
func holdPairedSnapshot(ctx context.Context, overlays []string, list bool) error {
	resolution, err := pairedSnapshot(ctx, overlays)
	if err != nil || resolution == nil {
		return err
	}
	if err := resolution.Refusal(); err != nil {
		return err
	}
	if list {
		printMounts(resolution.Mounts, true)
	}
	return nil
}

// pairedSnapshot resolves, through the standing project, the env.sqf under a writable .img of overlays.
//   - overlays are the resolved paths of a run. An env.sqf listed among them was resolved as a file of its own.
//   - It returns nil outside a project, with no .img, and when the project has nothing to answer for.
func pairedSnapshot(ctx context.Context, overlays []string) (*project.Resolution, error) {
	standing, err := standingProjectHere()
	if err != nil || standing == nil {
		return nil, err
	}
	img := writableImage(overlays)
	if img == "" || slices.ContainsFunc(overlays, func(o string) bool {
		path, _ := splitOverlayMode(o)
		return container.PairsWith(img, path)
	}) {
		return nil, nil
	}
	return standing.ResolveSnapshot(ctx, img)
}

// writableImage is the writable .img among overlays, without its mount mode, or "".
func writableImage(overlays []string) string {
	for _, overlay := range overlays {
		if path, _ := splitOverlayMode(overlay); utils.IsImg(path) {
			return path
		}
	}
	return ""
}

// projectDefaultDistro reports the distro every bare-name alias expands
// against: the standing project's selected root if there is one, else the
// configured default_distro. Every site that expands "<name>" to
// "<distro>/<name>" — completion, display, and expandBareName's build target
// — reads this instead of config.ResolvedDefaultDistro() directly, so
// `project set-distro` changes what all of them mean at once.
func projectDefaultDistro() string {
	if distro := projectSelectedDistro(); distro != "" {
		return distro
	}
	return config.ResolvedDefaultDistro()
}

// completionProject reads the standing project's lock once, for completion: the distro bare names expand under, and the names the project pins.
//   - Outside a project, with `--no-project`, or when its lock does not load, the distro is the configured default and nothing is pinned.
//   - Only `name/version` keys are pinned names. The root (`base:`), a path pin and a version constraint are not, and neither is a key with no version.
func completionProject() (distro string, pinned []string) {
	standing, err := standingProjectHere()
	if err != nil || standing == nil {
		return config.ResolvedDefaultDistro(), nil
	}
	distro = standing.DefaultDistro()
	for key := range standing.Lock.Pins {
		if key == lock.BaseKey || strings.HasPrefix(key, lock.PathPrefix) {
			continue
		}
		if dep, err := module.ParseDep(key); err == nil && !dep.Ranged() && dep.Version != "" {
			pinned = append(pinned, key)
		}
	}
	return distro, pinned
}

// projectSelectedDistro reports the distro named by the standing project's
// base pin, or "" when there is no project, no base pin, or its lookup fails
// for any reason — the safe default for a completion or display path, which
// falls back to the configured default_distro rather than erroring.
func projectSelectedDistro() string {
	standing, err := standingProjectHere()
	if err != nil || standing == nil {
		return ""
	}
	return standing.SelectedDistro()
}

// projectBaseImage resolves the project's locked root to a local path, for a caller standing in a project that did not request a root.
//   - It returns "" and no error otherwise, so ensureRootBaseImage falls through to the configured default.
//   - It is strict, unlike projectOverlays: an unresolved pin refuses naming `project restore`, never falling back to the machine's default_distro.
func projectBaseImage(ctx context.Context) (string, error) {
	standing, err := standingProjectHere()
	if err != nil || standing == nil {
		return "", err
	}
	announceProject(standing.Root)
	return standing.Base(ctx)
}

// splitOverlayMode separates a `:ro`/`:rw` mount mode from what it applies to.
func splitOverlayMode(overlay string) (value, suffix string) {
	for _, mode := range []string{":ro", ":rw"} {
		if trimmed, ok := strings.CutSuffix(overlay, mode); ok {
			return trimmed, mode
		}
	}
	return overlay, ""
}
