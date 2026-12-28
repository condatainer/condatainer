package mount

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/module"
)

// Source says where a binding came from.
type Source string

const (
	FromFlag    Source = "flag"
	FromGroup   Source = "group"
	FromDefault Source = "default"
)

// Binding is a slot and the overlay chosen for it.
type Binding struct {
	Decl
	// Requested is the overlay as typed or declared. Empty for an optional slot left unbound.
	Requested string
	Source    Source
}

// Bound reports whether the slot has an overlay.
func (b Binding) Bound() bool { return b.Requested != "" }

// ErrUnbound is matched by the error Bind returns when a slot has nothing to bind.
var ErrUnbound = errors.New("slot has no overlay")

// UnboundError lists the slots that have no default and were not bound.
type UnboundError struct {
	Slots []Decl
}

func (e *UnboundError) Error() string {
	names, flags := make([]string, len(e.Slots)), make([]string, len(e.Slots))
	for i, d := range e.Slots {
		names[i] = d.Name
		flags[i] = "--slot " + d.Name + "=OVERLAY"
	}
	subject := "slot " + names[0] + " has"
	if len(names) > 1 {
		subject = "slots " + strings.Join(names, ", ") + " have"
	}
	return fmt.Sprintf("%s no overlay: give %s", subject, strings.Join(flags, " "))
}

func (e *UnboundError) Is(target error) bool { return target == ErrUnbound }

// Request is what resolves the binding, in the #DEP: grammar: the overlay with the slot's type=, and with its range when the value is not one of its choices.
//   - A bound outside the value's version family is left out. CheckValue has shown the whole family is on its side, and a #DEP: refuses such a bound.
//   - A file is as written.
func (b Binding) Request() string {
	ranged := b.Ranged() && !(len(b.Choices) > 0 && b.Takes(b.Requested))
	if !ranged && b.Type == "" || !b.Bound() || module.IsPathDep(b.Requested) {
		return b.Requested
	}
	dep, err := module.ParseDep(b.Requested)
	if err != nil {
		return b.Requested
	}
	if ranged {
		for _, bound := range []struct{ from, to *string }{{&b.Min, &dep.Min}, {&b.Max, &dep.Max}} {
			if *bound.from != "" && (dep.Version == "" || (module.Dep{Version: dep.Version}).Satisfies(*bound.from)) {
				*bound.to = *bound.from
			}
		}
	}
	if b.Type != "" {
		dep.Type = b.Type
	}
	return dep.String()
}

// Refusal is the error for a value the slot does not take.
func (b Binding) Refusal() error {
	if b.Missing {
		return b.noLine()
	}
	takes := "it takes"
	if b.Distro != "" {
		takes = "on " + b.Distro + " it takes"
	}
	return fmt.Errorf("slot %q cannot be bound to %s; %s %s",
		b.Name, b.Requested, takes, strings.Join(b.ChoiceLabels(), ", "))
}

// noLine is the error for a slot that has a line per distro and none for this one.
func (b Binding) noLine() error {
	if b.Distro == "" {
		return fmt.Errorf("slot %q has a line per distro, and no default_distro is set", b.Name)
	}
	if b.Requested == "" {
		return fmt.Errorf("slot %q has no line for %s", b.Name, b.Distro)
	}
	return fmt.Errorf("slot %q has no line for %s, so it cannot be bound to %s", b.Name, b.Distro, b.Requested)
}

// Bind chooses an overlay for each slot from the --slot values, written NAME=OVERLAY.
//   - Of a slot with a line per distro, the line of distro is bound, as ForDistro picks it. A slot with no line for distro is refused, unless it is optional and no value is written for it.
//   - On a distro= line, a value is read as Under reads it.
//   - A value that names neither a slot nor a group the script declares is refused, listing both.
//   - A slot or group written twice is refused.
//   - A group takes a short name, and each of its slots takes the choice with that short name.
//   - A group is not written with one of its slots, and if one slot of a group is written, all of them are.
//   - An unbound slot takes its default. With none it stays unbound when optional, and is returned with no overlay. Otherwise it is reported in an *UnboundError.
//   - A short name from choices= stands for its overlay.
//   - A slot whose choices are closed takes a choice by its full name or its short name. Any other value completes against the choices, as Complete does, and one that completes to none is refused.
//   - A value that is a choice written under distro is taken as typed, so it names that overlay and no other.
//   - A slot with min= or max= refuses a file, and a value whose own version lies outside the range.
//   - distro is what a bare name expands under here.
//   - pinned reports whether a project pins an overlay. It is nil outside a project.
//   - The bindings are returned in the order the slots are declared. With an *UnboundError they hold every slot that did bind.
func Bind(decls []Decl, values []string, distro string, pinned func(overlay string) bool) ([]Binding, error) {
	decls = ForDistro(decls, distro)
	given := map[string]string{}
	groups := map[string]string{}
	for _, v := range values {
		name, overlay, ok := strings.Cut(v, "=")
		name, overlay = strings.TrimSpace(name), strings.TrimSpace(overlay)
		if !ok || name == "" || overlay == "" {
			return nil, fmt.Errorf("--slot %q is not NAME=OVERLAY", v)
		}
		if members := groupMembers(decls, name); len(members) > 0 && !declared(decls, name) {
			if _, ok := members[0].Aliases[overlay]; !ok {
				return nil, fmt.Errorf("group %q takes %s, not %q", name, strings.Join(slices.Sorted(maps.Keys(members[0].Aliases)), ", "), overlay)
			}
			if _, dup := groups[name]; dup {
				return nil, fmt.Errorf("group %q is bound twice", name)
			}
			groups[name] = overlay
			continue
		}
		if !declared(decls, name) {
			what := "slot"
			if len(groupNames(decls)) > 0 {
				what = "slot or group"
			}
			return nil, fmt.Errorf("no %s %q is declared; %s", what, name, declaredList(decls))
		}
		if _, dup := given[name]; dup {
			return nil, fmt.Errorf("slot %q is bound twice", name)
		}
		given[name] = overlay
	}
	if err := checkGroupValues(decls, given, groups); err != nil {
		return nil, err
	}

	var out []Binding
	var unbound []Decl
	for _, d := range decls {
		b := Binding{Decl: d}
		switch overlay, ok := given[d.Name]; {
		case d.Missing:
			if ok || !d.Optional {
				b.Requested = overlay
				return nil, b.noLine()
			}
		case d.Group != "" && groups[d.Group] != "":
			b.Requested, b.Source = d.Aliases[groups[d.Group]], FromGroup
		case ok:
			typed := overlay
			if full, short := d.Aliases[overlay]; short {
				overlay = full
			} else {
				overlay = d.Under(overlay)
			}
			b.Requested, b.Source = overlay, FromFlag
			if err := d.CheckValue(overlay); err != nil && !(len(d.Choices) > 0 && d.Takes(overlay)) {
				return nil, err
			}
			if !d.Open && !d.Takes(overlay) && !d.Takes(module.ShortForm(distro, overlay)) {
				choice, found := d.Complete(overlay, distro, pinned)
				if !found {
					b.Requested = typed
					return nil, b.Refusal()
				}
				b.Requested = choice
			}
		case d.Default != "":
			b.Requested, b.Source = d.Default, FromDefault
		case d.Optional:
		default:
			unbound = append(unbound, d)
			continue
		}
		out = append(out, b)
	}
	if len(unbound) > 0 {
		return out, &UnboundError{Slots: unbound}
	}
	return out, nil
}

func declared(decls []Decl, name string) bool {
	for _, d := range decls {
		if d.Name == name {
			return true
		}
	}
	return false
}

func declaredList(decls []Decl) string {
	if len(decls) == 0 {
		return "the script declares no slots"
	}
	names := make([]string, len(decls))
	for i, d := range decls {
		names[i] = d.Name
	}
	for _, g := range groupNames(decls) {
		names = append(names, g+" (group)")
	}
	return "the script declares " + strings.Join(names, ", ")
}

// groupNames lists the groups in the order their first slot is declared.
func groupNames(decls []Decl) []string {
	var out []string
	for _, d := range decls {
		if d.Group != "" && !slices.Contains(out, d.Group) {
			out = append(out, d.Group)
		}
	}
	return out
}

// groupMembers are the slots of a group, in declaration order.
func groupMembers(decls []Decl, group string) []Decl {
	var out []Decl
	for _, d := range decls {
		if d.Group == group {
			out = append(out, d)
		}
	}
	return out
}

// checkGroupValues refuses a group written with one of its slots, and a group of which only some slots are written.
func checkGroupValues(decls []Decl, given, groups map[string]string) error {
	for _, group := range groupNames(decls) {
		members := groupMembers(decls, group)
		var set, unset []string
		for _, d := range members {
			if _, ok := given[d.Name]; ok {
				set = append(set, d.Name)
			} else {
				unset = append(unset, d.Name)
			}
		}
		switch {
		case groups[group] != "" && len(set) > 0:
			return fmt.Errorf("group %q is written with its slot %s; write the group, or write every slot of it", group, strings.Join(set, ", "))
		case groups[group] == "" && len(set) > 0 && len(unset) > 0:
			return fmt.Errorf("slot %s is written but %s, in group %q, is not; write %s too, or give the group %s one value for all: %s",
				strings.Join(set, ", "), strings.Join(unset, ", "), group, strings.Join(unset, ", "), group, strings.Join(slices.Sorted(maps.Keys(members[0].Aliases)), ", "))
		}
	}
	return nil
}

// GroupValues maps each group to the short name that all of its slots are bound to, given the exact overlay each slot is bound to.
//   - A group whose slots are not all bound to one short name, such as when a slot holds an overlay outside its choices, has no value.
func GroupValues(decls []Decl, overlays map[string]string) map[string]string {
	values := map[string]string{}
	broken := map[string]bool{}
	for _, d := range decls {
		if d.Group == "" {
			continue
		}
		short, ok := d.ShortName(overlays[d.Name])
		if prev, seen := values[d.Group]; !ok || (seen && prev != short) {
			broken[d.Group] = true
			continue
		}
		values[d.Group] = short
	}
	for group := range broken {
		delete(values, group)
	}
	return values
}
