package helper

import (
	"context"
	"fmt"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/utils"
)

// SlotMount is a bound slot and the overlay it mounts.
type SlotMount struct {
	Binding mount.Binding
	// Name is the exact overlay name.
	Name string
	Path string
}

// ResolveSlots binds the helper's slots from values, written SLOT=OVERLAY, and resolves each to an overlay file.
//   - A slot with no default and no value is a *mount.UnboundError.
//   - The line of the distro is taken, and a closed list completes a value against its choices, preferring one the project pins, as mount.Bind does.
//   - A missing overlay is added to prep for the job to install, as for a required #DEP:. An optional slot is never built, and one whose overlay is not installed is skipped.
//   - Each installed overlay is checked for the variables and commands its slot needs, and two slots may not export one variable differently.
//   - The mounts come in the order the slots are declared. A slot left unbound or skipped mounts nothing.
func ResolveSlots(ctx context.Context, cwd string, decls []mount.Decl, values []string, noProject bool, prep *Preparation) ([]SlotMount, error) {
	if len(decls) == 0 && len(values) == 0 {
		return nil, nil
	}
	distro, pinned, err := slotContext(cwd, noProject)
	if err != nil {
		return nil, err
	}
	bindings, err := mount.Bind(decls, values, distro, pinned)
	if err != nil {
		return nil, err
	}
	var bound []mount.Binding
	var requests []string
	for _, b := range bindings {
		if b.Bound() {
			bound = append(bound, b)
			requests = append(requests, b.Request())
		}
	}
	if len(bound) == 0 {
		return nil, nil
	}
	// An optional slot resolves from what is installed, with nothing built. The rest are built when missing, as a required #DEP: is.
	logger := logging.FromContext(ctx)
	paths := make([]string, len(bound))
	standing, err := standingFor(cwd, noProject)
	if err != nil {
		return nil, err
	}
	var toBuild []int
	var buildNames []string
	for i, b := range bound {
		if !b.Optional {
			toBuild, buildNames = append(toBuild, i), append(buildNames, b.Request())
			continue
		}
		// A pinned one absent here is restored, also for an optional slot.
		if standing != nil {
			if paths[i], err = prep.restorable(ctx, standing, cwd, b.Request()); err != nil {
				return nil, err
			}
			if paths[i] != "" {
				continue
			}
		}
		found, err := ResolveOptionalOverlays(ctx, cwd, []string{b.Request()}, noProject)
		if err != nil {
			return nil, err
		}
		if len(found) > 0 && found[0].Path != "" {
			paths[i] = found[0].Path
			continue
		}
		logger.Info(fmt.Sprintf("slot %s: %s is not installed, skipped", b.Name, b.Requested), "kind", "note")
	}
	if len(toBuild) > 0 {
		got, err := CheckRequiredOverlays(ctx, cwd, buildNames, noProject, prep)
		if err != nil {
			return nil, err
		}
		for k, i := range toBuild {
			paths[i] = got[k]
		}
	}
	var resolved []mount.Resolved
	var mounts []SlotMount
	var mounted []mount.Binding
	var mountedRequests []string
	for i, b := range bound {
		if paths[i] == "" {
			continue
		}
		r := mount.Resolved{Binding: b, Path: paths[i]}
		// One the job installs has no file to check yet, and is known by its name.
		name := paths[i]
		if utils.FileExists(paths[i]) {
			if name, err = mount.Check(r); err != nil {
				return nil, err
			}
			resolved = append(resolved, r)
		}
		mounts = append(mounts, SlotMount{Binding: b, Name: name, Path: paths[i]})
		mounted, mountedRequests = append(mounted, b), append(mountedRequests, requests[i])
	}
	if err := mount.Collisions(resolved); err != nil {
		return nil, err
	}
	noteUnpinnedSlots(ctx, cwd, mounted, mountedRequests, noProject)
	return mounts, nil
}

// SlotDistro is the distro a slot value completes under for a launch at cwd.
func SlotDistro(cwd string, noProject bool) (string, error) {
	distro, _, err := slotContext(cwd, noProject)
	return distro, err
}

// SlotsAt is each slot of decls as a launch at cwd reads it, an empty cwd being the current directory.
//   - Of a slot with a line per distro, it is the line of the distro there.
//   - A project that cannot be read leaves the configured distro. A launch reports it.
func SlotsAt(decls []mount.Decl, cwd string) []mount.Decl {
	distro, err := SlotDistro(utils.ResolveWD(cwd), false)
	if err != nil {
		distro = config.ResolvedDefaultDistro()
	}
	return mount.ForDistro(decls, distro)
}

// slotContext is what a slot value completes under at cwd: the distro, and whether the standing project pins an overlay.
//   - pinned is nil outside a project or with noProject, and the distro is then the configured one.
func slotContext(cwd string, noProject bool) (distro string, pinned func(string) bool, err error) {
	var standing *project.Standing
	if !noProject {
		if standing, err = project.StandingAt(cwd); err != nil {
			return "", nil, err
		}
	}
	if standing != nil {
		pinned = func(overlay string) bool {
			_, ok := standing.Lock.Pins[overlay]
			return ok
		}
	}
	return standing.DefaultDistro(), pinned, nil
}

// noteUnpinnedSlots says which slot overlays have no pin of their own in the standing project, and what each mounts.
func noteUnpinnedSlots(ctx context.Context, cwd string, bound []mount.Binding, requests []string, noProject bool) {
	if noProject {
		return
	}
	standing, err := project.StandingAt(cwd)
	if err != nil || standing == nil {
		return
	}
	found, err := standing.ResolveNames(ctx, cwd, requests)
	if err != nil {
		return
	}
	logger := logging.FromContext(ctx)
	for i, m := range found {
		switch {
		case !m.Unrecorded(bound[i].Requested) || utils.IsImg(m.Path):
		case m.Name == "":
			logger.Info(fmt.Sprintf("slot %s: %s (not pinned)", bound[i].Name, bound[i].Requested), "kind", "note")
		default:
			logger.Info(fmt.Sprintf("slot %s: %s -> %s (not pinned)", bound[i].Name, bound[i].Requested, m.Name), "kind", "note")
		}
	}
}

// slotPaths are the overlay files of the mounts, in order.
func slotPaths(mounts []SlotMount) []string {
	out := make([]string, len(mounts))
	for i, m := range mounts {
		out[i] = m.Path
	}
	return out
}

// SlotNames maps each bound slot to the exact overlay it mounts, and a file to the value it was bound with. It is nil when no slot is bound.
func (p *RunPlan) SlotNames() map[string]string {
	if len(p.Slots) == 0 {
		return nil
	}
	names := make(map[string]string, len(p.Slots))
	for _, m := range p.Slots {
		names[m.Binding.Name] = m.Name
		if module.IsPathDep(m.Binding.Requested) {
			names[m.Binding.Name] = m.Binding.Requested
		}
	}
	return names
}

// RestoreSlots turns the slots a past run mounted into --slot values for the slots the script declares now.
//   - The values come in the order the slots are declared, each with the exact overlay that run mounted.
//   - distro is what a bare name expands under here, and picks the line of a slot with one per distro.
func RestoreSlots(decls []mount.Decl, recorded map[string]string, distro string) []string {
	var values []string
	for _, d := range mount.ForDistro(decls, distro) {
		if overlay, ok := recorded[d.Name]; ok && restorable(d, overlay, distro) {
			values = append(values, d.Name+"="+overlay)
		}
	}
	return values
}

// FilterSlots keeps the recorded slots the script declares now and still takes. It is nil when none is kept.
//   - A slot the script no longer declares, and an overlay a closed list no longer takes, are dropped.
func FilterSlots(decls []mount.Decl, recorded map[string]string, distro string) map[string]string {
	var kept map[string]string
	for _, d := range mount.ForDistro(decls, distro) {
		if overlay, ok := recorded[d.Name]; ok && restorable(d, overlay, distro) {
			if kept == nil {
				kept = map[string]string{}
			}
			kept[d.Name] = overlay
		}
	}
	return kept
}

// restorable reports whether d still takes overlay, as written or as a choice written under distro.
func restorable(d mount.Decl, overlay, distro string) bool {
	return !d.Missing && (d.Open || d.Takes(overlay) || d.Takes(module.ShortForm(distro, overlay)))
}
