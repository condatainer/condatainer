package cmd

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/runtime/runscript"
	"github.com/condatainer/condatainer/internal/scheduler/jobrequest"
	"github.com/condatainer/condatainer/internal/utils"
)

// slotMount is a bound slot and the overlay it mounts.
type slotMount struct {
	Binding mount.Binding
	// Name is the exact overlay name the mounted overlay records.
	Name string
	Path string
	// Mount is what the bound value resolved to, and InProject is set when the lock was consulted.
	Mount     project.Mount
	InProject bool
}

// written is the slot's overlay as a #DEP: line is written, and what a reader must know of it.
//   - A name is followed by what it mounts: in a project name@identity, outside one the name when it became another.
//   - A file is written as the path.
func (m slotMount) written() (text string, notes []string) {
	value := m.Binding.Requested
	mounted := m.Mount
	mounted.Name = m.Name
	var target string
	if m.InProject {
		target, notes = mountParts(mounted)
	} else if m.Name != value {
		target = m.Name
	}
	if module.IsPathDep(value) || target == "" {
		return value, notes
	}
	return value + " → " + target, notes
}

// slotPlan is a script's slots, bound to installed overlays and checked.
type slotPlan struct {
	Bindings []mount.Binding
	Mounts   []slotMount
}

// Paths are the overlay files to mount, in the order the slots are declared.
func (p *slotPlan) Paths() []string {
	if p == nil {
		return nil
	}
	paths := make([]string, len(p.Mounts))
	for i, m := range p.Mounts {
		paths[i] = m.Path
	}
	return paths
}

// Flags are the --slot arguments a submitted job runs with: every bound slot, by exact name.
//   - A file is repeated as it was bound, since its overlay's name would mount an installed one.
func (p *slotPlan) Flags() []string {
	if p == nil {
		return nil
	}
	flags := make([]string, len(p.Mounts))
	for i, m := range p.Mounts {
		value := m.Name
		if module.IsPathDep(m.Binding.Requested) {
			value = m.Binding.Requested
		}
		flags[i] = "--slot=" + utils.ShellQuote(m.Binding.Name+"="+value)
	}
	return flags
}

// slotSubjects is what a script's conditional headers match against: the exact overlay of each bound slot, and the short name of each bound group.
//   - plan is nil when the script declares no slots, or when they could not be bound. Nothing is bound then, so a conditional header takes its fallback.
func slotSubjects(plan *slotPlan) jobrequest.Subjects {
	subjects := jobrequest.Subjects{Bound: map[string]string{}}
	if plan == nil {
		return subjects
	}
	decls := make([]mount.Decl, len(plan.Bindings))
	for i, b := range plan.Bindings {
		decls[i] = b.Decl
	}
	for _, m := range plan.Mounts {
		subjects.Bound[m.Binding.Name] = m.Name
	}
	for group, short := range mount.GroupValues(decls, subjects.Bound) {
		subjects.Bound[group] = short
	}
	return subjects
}

// errSlotUnresolved lists the overlays of bound slots that are missing or cannot be used, each with its slot.
type errSlotUnresolved struct {
	Unresolved []project.Unresolved
	// Bindings are all slots of the script, and Found is those whose overlay is here, for a preview to list beside the others.
	Bindings []mount.Binding
	Found    []slotMount
}

func (e *errSlotUnresolved) Error() string {
	reasons := make([]string, len(e.Unresolved))
	for i, u := range e.Unresolved {
		reasons[i] = u.Shown() + ": " + u.Reason
	}
	return strings.Join(reasons, "; ")
}

// planSlots binds the script's #SLOT: headers from the --slot values, and resolves each to an installed overlay.
//   - It returns nil when the script declares no slots and none was given.
//   - A slot with no default and no value is an *mount.UnboundError, and an overlay that is not installed is in an *errSlotUnresolved. It never builds.
//   - A closed list completes a value against its choices, preferring one the project pins, as mount.Bind does.
//   - Each overlay is then checked for the variables and commands the slot needs, and two slots may not export one variable differently.
//   - script is the script's path, and inProject is set when the run resolves through the standing project.
//   - In a project, a value resolves through the pins, and what no pin answers mounts as outside one.
//   - A relative file the script lists, as a default or a choice, is read as its #DEP: is. Any other is read as typed.
func planSlots(ctx context.Context, header runscript.Header, values []string, script string, inProject bool) (*slotPlan, error) {
	decls := header.Slots
	if len(decls) == 0 && len(values) == 0 {
		return nil, nil
	}
	var standing *project.Standing
	var pinned func(string) bool
	if inProject {
		var err error
		if standing, err = standingProjectHere(); err != nil {
			return nil, err
		}
		if standing != nil {
			script = scriptInRoot(standing.Root, script)
			pinned = func(overlay string) bool {
				_, ok := standing.Lock.Pins[overlay]
				return ok
			}
		}
	}
	bindings, err := mount.Bind(decls, values, projectDefaultDistro(), pinned)
	if err != nil {
		return nil, err
	}

	var bound []mount.Binding
	var requests []lock.Request
	for _, b := range bindings {
		if !b.Bound() {
			continue
		}
		scriptDir := ""
		if script != "" && slices.Contains(b.Listed(), b.Requested) {
			scriptDir = filepath.Dir(script)
		}
		request, reason := standing.Declare(b.Request(), scriptDir, "")
		if reason != "" {
			return nil, fmt.Errorf("%s: %s", b.Request(), reason)
		}
		bound, requests = append(bound, b), append(requests, request)
	}
	plan := &slotPlan{Bindings: bindings}
	if len(bound) == 0 {
		return plan, nil
	}

	mounts, unresolved, err := resolveSlotMounts(ctx, requests, standing)
	if err != nil {
		return nil, err
	}
	unresolved = withSlots(unresolved, requests, bound)
	var here []slotMount
	var resolved []mount.Resolved
	next := 0
	for _, b := range bound {
		// A request that is unresolved has no mount, and the others keep their order.
		if slices.ContainsFunc(unresolved, func(u project.Unresolved) bool { return u.Slot == b.Name }) || next == len(mounts) {
			continue
		}
		m := mounts[next]
		next++
		if slotMountMissing(m) {
			unresolved = append(unresolved, project.Unresolved{Request: b.Request(), Slot: b.Name, Missing: true, Reason: "not installed"})
			continue
		}
		// The pin of the very overlay bound is the slot's own, though a range made the request another key.
		m.Borrowed = m.Borrowed && m.Unrecorded(b.Requested)
		here = append(here, slotMount{Binding: b, Name: m.Name, Path: m.Path, Mount: m, InProject: standing != nil})
		resolved = append(resolved, mount.Resolved{Binding: b, Path: m.Path})
	}
	if len(unresolved) > 0 {
		return nil, &errSlotUnresolved{Unresolved: unresolved, Bindings: bindings, Found: here}
	}
	for i, r := range resolved {
		name, err := mount.Check(r)
		if err != nil {
			return nil, err
		}
		here[i].Name = name
	}
	plan.Mounts = here
	if err := mount.Collisions(resolved); err != nil {
		return nil, err
	}
	return plan, nil
}

// slotMountMissing reports whether a slot's overlay is not installed: nothing answered it, or it is a file that is not there.
func slotMountMissing(m project.Mount) bool {
	return m.Path == "" || m.Unpinned && !utils.FileExists(m.Path)
}

// withSlots names the slot each unresolved overlay is for. requests are those of the bound slots, in the same order.
//   - A problem of the lock itself is for no slot.
func withSlots(unresolved []project.Unresolved, requests []lock.Request, bound []mount.Binding) []project.Unresolved {
	named := make([]bool, len(requests))
	out := slices.Clone(unresolved)
	for i, u := range out {
		for j, request := range requests {
			if !named[j] && request.Declaration() == u.Declaration() {
				named[j], out[i].Slot = true, bound[j].Name
				break
			}
		}
	}
	return out
}

// resolveSlotMounts resolves slot overlays as `#DEP:` does, with nothing printed. standing is nil outside a project.
func resolveSlotMounts(ctx context.Context, requests []lock.Request, standing *project.Standing) ([]project.Mount, []project.Unresolved, error) {
	opts := project.ResolveOptions{LiveResolve: true, Distro: projectDefaultDistro(), Uncached: true}
	if standing == nil {
		mounts, err := project.ResolveUnlocked(ctx, requests, opts)
		return mounts, nil, err
	}
	resolution, err := project.Resolve(ctx, standing.Root, standing.Lock, requests, opts)
	if err != nil {
		return nil, nil, err
	}
	return resolution.Mounts, resolution.Unresolved, nil
}

// printSlots says what each slot mounts, as printMounts says it for a #DEP:.
//   - In a project every slot is shown. Outside one, only a value that became a different name.
func printSlots(plan *slotPlan) {
	if plan == nil {
		return
	}
	for _, m := range plan.Mounts {
		text, notes := m.written()
		if m.InProject || text != m.Binding.Requested {
			utils.PrintMessage("slot %s: %s", m.Binding.Name, withNotes(text, notes))
		}
	}
}

// printDryRunSlots lists each slot in the order it is declared, with the overlay it binds to and why.
//   - A slot whose overlay is missing or cannot be used is listed with the reason, beside the others.
//   - Slots that cannot be bound at all are one line with the reason.
func printDryRunSlots(ctx context.Context, header runscript.Header, script string, inProject bool) {
	if len(header.Slots) == 0 && len(runSlots) == 0 {
		return
	}
	fmt.Printf("%s\n", utils.StyleTitle("Slots:"))
	plan, err := planSlots(ctx, header, runSlots, script, inProject)
	failed := &errSlotUnresolved{}
	switch {
	case err == nil:
		failed.Bindings, failed.Found = plan.Bindings, plan.Mounts
	case !errors.As(err, &failed):
		fmt.Printf("  %s %v\n", utils.StyleError("✗"), err)
		return
	}
	lines := map[string]string{}
	for _, m := range failed.Found {
		note := string(m.Binding.Source)
		if m.Binding.Source == mount.FromGroup {
			note += " " + m.Binding.Group
		}
		text, notes := m.written()
		lines[m.Binding.Name] = withNotes(text, append([]string{note}, notes...))
	}
	for _, u := range failed.Unresolved {
		slot := u.Slot
		u.Slot = ""
		line := fmt.Sprintf("%s %s  (%s)", utils.StyleError("✗"), u.Shown(), u.Reason)
		if slot == "" {
			fmt.Printf("  %s\n", line)
			continue
		}
		lines[slot] = line
	}
	for _, b := range failed.Bindings {
		line, ok := lines[b.Name]
		switch {
		case ok:
			fmt.Printf("  %-12s %s\n", b.Name, line)
		case !b.Bound():
			fmt.Printf("  %-12s (not bound)\n", b.Name)
		}
	}
}

// printDryRunConditions lists the line each conditional resource header chose, and why.
func printDryRunConditions(conditions []jobrequest.Condition) {
	if len(conditions) == 0 {
		return
	}
	fmt.Printf("%s\n", utils.StyleTitle("Conditions:"))
	for _, c := range conditions {
		fmt.Printf("  %-6s %s  line %d, %s\n", c.Key, c.Value, c.Line, c.Because)
	}
}
