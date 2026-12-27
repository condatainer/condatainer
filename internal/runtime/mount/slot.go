// Package mount reads the #SLOT: headers of a script, binds each slot to an overlay, and checks what the bound overlay provides.
package mount

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
)

// ErrInvalidSlot is returned for a #SLOT: header that is not usable.
var ErrInvalidSlot = errors.New("invalid slot declaration")

// Decl is one #SLOT: declaration.
type Decl struct {
	// Name is the slot name: letters, digits and underscores, starting with a letter.
	Name string
	// Default is the overlay used when nothing is bound. Empty when the slot has none.
	Default string
	// Choices are the overlays the script supports, each named in full. Empty means the slot takes any overlay.
	Choices []string
	// Aliases maps a short name written in choices= to its overlay. A short name stands for that overlay in --slot and default=.
	Aliases map[string]string
	// Open is set when choices= ends in *: the choices are offered, and any other overlay is taken too.
	Open bool
	// Group names the set of slots that one --slot value binds together by short name. Empty when the slot is in none.
	Group string
	// Env lists the variables the bound overlay must export.
	Env []string
	// Bin lists what the bound overlay must provide: a command it puts on PATH, or an absolute path it holds.
	Bin []string
	// Min and Max are min= and max=, the range the bound release must be in. Empty when the slot has none.
	Min, Max string
	// Type is type=, the type the bound overlay must have. Empty takes any.
	Type artifact.Type
	// Optional lets the slot stay unbound.
	Optional bool
	// Desc is desc=, what the slot is for.
	Desc string
	// Distro is distro=, the distro the line is for, and Default, Choices and Aliases then name that distro's overlays. Empty on a line for every distro.
	Distro string
	// Missing is set by ForDistro on a slot with no line for Distro.
	Missing bool
	// Sort is sort=, the order choices= keeps, which lint checks.
	Sort notation.Sort
	// Line is the 1-based line of the header.
	Line int
}

// Listed returns the overlays the declaration names: the default, then each choice. An empty one is left out.
//   - Listing an overlay says the script uses it, so a project pins it and an install builds it.
func (d Decl) Listed() []string {
	var out []string
	for _, name := range append([]string{d.Default}, d.Choices...) {
		if name != "" {
			out = append(out, name)
		}
	}
	return out
}

// Declarations is Listed as a resolver reads it: each name with the slot's type=, and a file as written.
func (d Decl) Declarations() []string {
	out := d.Listed()
	if d.Type != "" {
		for i, name := range out {
			if !module.IsPathDep(name) {
				out[i] = name + " type=" + string(d.Type)
			}
		}
	}
	return out
}

// RunLine is a run script's #SLOT: line.
type RunLine struct {
	Name    string         `part:",value" doc:"the slot name: letters, digits and underscores, starting with a letter"`
	Default string         `part:"default" doc:"The overlay used when '--slot' does not name the slot. It is one of the choices, when those are written. It may be a short name from 'choices='."`
	Choices *Choices       `part:"choices" doc:"The overlays the slot takes, each in full or as 'short=overlay'. A last '*' accepts others too."`
	Env     []string       `part:"env" doc:"Variables the overlay must set."`
	Bin     []string       `part:"bin" doc:"What the overlay must provide: a command in '{prefix}/bin', or an absolute path such as '/usr/bin/R'."`
	Min     module.Version `part:"min" doc:"The lowest release it takes."`
	Max     module.Version `part:"max" doc:"The highest release it takes."`
	Type    module.Type    `part:"type" doc:"The type the overlay must have: 'os', 'app' or 'data'."`
	Group   string         `part:"group" doc:"A name for slots that one '--slot' value fills together. Each lists the same short names."`
	Desc    string         `part:"desc" doc:"What the slot is for."`
	Sort    notation.Sort  `part:"sort" doc:"The order the choices are written in: 'up' or 'down'."` // the order choices= keeps, which lint and the updater read
	Line    int            `part:",line"`
}

// HelperLine is a helper's #SLOT: line. It takes optional= where a run slot takes group=.
type HelperLine struct {
	Name     string         `part:",value" doc:"the slot name: letters, digits and underscores, starting with a letter"`
	Distro   string         `part:"distro" doc:"The distro the line is for, such as 'ubuntu24'. 'choices=' are then written 'name/version', and are OS overlays of that distro. A slot may have one line for each distro."`
	Default  string         `part:"default" doc:"The overlay used when '--slot' does not name the slot. It is one of the choices, when those are written. It may be a short name from 'choices='."`
	Choices  *Choices       `part:"choices" doc:"The overlays the slot takes, each in full or as 'short=overlay'. A last '*' accepts others too."`
	Env      []string       `part:"env" doc:"Variables the overlay must set."`
	Bin      []string       `part:"bin" doc:"What the overlay must provide: a command in '{prefix}/bin', or an absolute path such as '/usr/bin/R'."`
	Min      module.Version `part:"min" doc:"The lowest release it takes."`
	Max      module.Version `part:"max" doc:"The highest release it takes."`
	Type     module.Type    `part:"type" doc:"The type the overlay must have: 'os', 'app' or 'data'."`
	Optional bool           `part:"optional" doc:"The slot may stay empty, and an overlay that is not installed is skipped. It takes no 'default='. A slot with neither must be filled."`
	Desc     string         `part:"desc" doc:"What the slot is for."`
	Sort     notation.Sort  `part:"sort" doc:"The order the choices are written in: 'up' or 'down'."`
	Line     int            `part:",line"`
}

// Choices is the choices= of a slot: a list of overlays, each written in full or as short=overlay, and a trailing * that leaves the slot open.
type Choices struct {
	Overlays []string
	Aliases  map[string]string // short name to overlay
	Open     bool
}

// UnmarshalText reads a choices= list written with no quotes, split at its commas.
func (c *Choices) UnmarshalText(b []byte) error {
	return c.UnmarshalList(strings.Split(string(b), ","))
}

// UnmarshalList reads a choices= list already split into its entries.
//   - A short name is letters, digits and underscores, starting with a letter, and is written once.
//   - An overlay is named in full, by the character rule, or is an overlay file, and is listed once.
func (c *Choices) UnmarshalList(entries []string) error {
	var list notation.List
	if err := list.UnmarshalList(entries); err != nil {
		return err
	}
	out := Choices{Open: list.Open}
	for _, entry := range list.Entries {
		short, overlay, named := strings.Cut(entry, "=")
		if !named {
			overlay = entry
		} else if !utils.IsName(short) {
			return fmt.Errorf("%s: %q is not a short name: letters, digits and underscores, starting with a letter", entry, short)
		}
		if err := checkOverlayName(overlay); err != nil {
			return fmt.Errorf("%s: %w", entry, err)
		}
		if slices.Contains(out.Overlays, overlay) {
			return fmt.Errorf("%s is listed twice", overlay)
		}
		out.Overlays = append(out.Overlays, overlay)
		if named {
			if out.Aliases == nil {
				out.Aliases = map[string]string{}
			}
			if _, dup := out.Aliases[short]; dup {
				return fmt.Errorf("the short name %q is written twice", short)
			}
			out.Aliases[short] = overlay
		}
	}
	*c = out
	return nil
}

// Run checks a run script's #SLOT: lines, decoded by its header struct, and returns their declarations in the order written.
//   - A problem is an error naming the line. What did check is returned with it.
//   - The value is the slot name, and a name written twice is refused.
//   - default= and each choices= entry name one overlay in full, or an overlay file. A bare name, a {KEY} token and a name that breaks the character rule are refused.
//   - The default must be one of choices=. A list that ends in * leaves the slot open to any other overlay.
//   - group= joins slots that one --slot value binds by short name. Such a slot needs a short name on every choice.
//   - The slots of a group list the same short names, and their defaults are all given or all left out, each with one short name. A group name is not a slot name.
func Run(lines []RunLine) ([]Decl, error) {
	decls := make([]Decl, 0, len(lines))
	var problems []error
	for _, l := range lines {
		d, err := l.decl()
		if err != nil {
			problems = append(problems, err)
			continue
		}
		decls = append(decls, d)
	}
	return checkAll(decls, problems)
}

func (l RunLine) decl() (Decl, error) {
	d, err := newDecl(l.Name, l.Default, l.Choices, l.Env, l.Bin, string(l.Min), string(l.Max), l.Type, l.Desc, l.Line)
	d.Sort = l.Sort
	if err != nil || l.Group == "" {
		return d, err
	}
	if !utils.IsName(l.Group) {
		return Decl{}, invalid(l.Line, "group=%s is not a group name: letters, digits and underscores, starting with a letter", l.Group)
	}
	if len(d.Choices) == 0 || len(d.Aliases) != len(d.Choices) {
		return Decl{}, invalid(l.Line, "group=%s needs choices= with a short name on every choice", l.Group)
	}
	d.Group = l.Group
	return d, nil
}

// Helper is Run for a helper's lines, whose slot takes optional=true and no group=.
//   - optional=true lets the slot stay unbound, and cannot have a default, which would bind it.
//   - Its default and choices are names. A file is refused.
func Helper(lines []HelperLine) ([]Decl, error) {
	decls := make([]Decl, 0, len(lines))
	var problems []error
	for _, l := range lines {
		d, err := l.decl()
		if err != nil {
			problems = append(problems, err)
			continue
		}
		decls = append(decls, d)
	}
	return checkAll(decls, problems)
}

func (l HelperLine) decl() (Decl, error) {
	d, err := newDecl(l.Name, l.Default, l.Choices, l.Env, l.Bin, string(l.Min), string(l.Max), l.Type, l.Desc, l.Line)
	switch {
	case err != nil:
		return Decl{}, err
	case l.Optional && d.Default != "":
		return Decl{}, invalid(l.Line, "optional=true cannot have a default=, since a default would bind the slot")
	}
	if i := slices.IndexFunc(d.Listed(), module.IsPathDep); i >= 0 {
		return Decl{}, invalid(l.Line, "a helper names overlays, and %s is a file", d.Listed()[i])
	}
	d.Optional, d.Sort = l.Optional, l.Sort
	if l.Distro == "" {
		return d, nil
	}
	return d, d.underDistro(l.Distro)
}

// underDistro makes d the line of distro: its default and choices, written NAME/VERSION, become that distro's overlays.
func (d *Decl) underDistro(distro string) error {
	if module.CheckName(distro, false) != nil || strings.Contains(distro, "/") {
		return invalid(d.Line, "distro=%s is not a distro name", distro)
	}
	if len(d.Choices) == 0 {
		return invalid(d.Line, "distro= needs choices=")
	}
	if i := slices.IndexFunc(d.Listed(), func(v string) bool { return strings.Count(v, "/") != 1 }); i >= 0 {
		return invalid(d.Line, "%s is not NAME/VERSION, which a distro= line lists", d.Listed()[i])
	}
	under := func(v string) string { return distro + "/" + v }
	d.Distro = distro
	if d.Default != "" {
		d.Default = under(d.Default)
	}
	for i, c := range d.Choices {
		d.Choices[i] = under(c)
	}
	for short, c := range d.Aliases {
		d.Aliases[short] = under(c)
	}
	return nil
}

// ForDistro returns one declaration for each slot name, in the order the names are first written: of a slot with a line per distro, the line of distro.
//   - A slot with no line for distro is Missing, and Optional only when every line of it is. It keeps the desc= of its first line.
func ForDistro(decls []Decl, distro string) []Decl {
	var out []Decl
	at := map[string]int{}
	for _, d := range decls {
		i, seen := at[d.Name]
		if d.Distro != "" && (d.Distro != distro || d.Missing) {
			missing := Decl{Name: d.Name, Distro: distro, Missing: true, Optional: d.Optional, Desc: d.Desc, Line: d.Line}
			switch {
			case !seen:
				at[d.Name] = len(out)
				out = append(out, missing)
			case out[i].Missing:
				out[i].Optional = out[i].Optional && d.Optional
			}
			continue
		}
		if seen {
			out[i] = d
			continue
		}
		at[d.Name] = len(out)
		out = append(out, d)
	}
	return out
}

// Under is value as the slot reads it. On a distro= line, a name of a module the line lists is that distro's overlay. Any other value is as written.
func (d Decl) Under(value string) string {
	if d.Distro == "" || module.IsPathDep(value) {
		return value
	}
	name, _, _ := strings.Cut(value, "/")
	if slices.ContainsFunc(d.Choices, func(c string) bool { return strings.HasPrefix(c, d.Distro+"/"+name+"/") }) {
		return d.Distro + "/" + value
	}
	return value
}

// Short is overlay as a user writes it: without the distro of the slot's distro= line.
func (d Decl) Short(overlay string) string {
	if d.Distro == "" {
		return overlay
	}
	return module.ShortForm(d.Distro, overlay)
}

// ParseHelper reads the #SLOT: lines of a helper's header block and checks them as Helper does.
func ParseHelper(text []byte) ([]Decl, error) {
	var lines []HelperLine
	var problems []error
	for _, a := range notation.Scan(text) {
		if a.Key != "#SLOT" {
			continue
		}
		var l HelperLine
		if _, err := notation.Decode(a, &l); err != nil {
			var at *notation.Error
			if errors.As(err, &at) {
				at.Err = utils.Refuse(ErrInvalidSlot, "%w", at.Err)
			}
			problems = append(problems, err)
			continue
		}
		lines = append(lines, l)
	}
	decls, err := Helper(lines)
	return decls, errors.Join(append(problems, err)...)
}

// invalid is the error for a slot line that breaks a rule of its own.
func invalid(line int, format string, args ...any) error {
	return &notation.Error{Key: "#SLOT", Line: line, Err: utils.Refuse(ErrInvalidSlot, format, args...)}
}

// newDecl checks what both kinds of slot line share and makes the declaration.
//   - With min= or max=, the default and every choice must be a release in range, so a data overlay or a file cannot be listed.
func newDecl(name, def string, choices *Choices, env, bin []string, lo, hi string, typ module.Type, desc string, line int) (Decl, error) {
	if !utils.IsName(name) {
		return Decl{}, invalid(line, "%q is not a slot name: letters, digits and underscores, starting with a letter", name)
	}
	d := Decl{Name: name, Env: env, Bin: bin, Min: lo, Max: hi, Type: artifact.Type(typ), Desc: desc, Line: line}
	if choices != nil {
		d.Choices, d.Aliases, d.Open = choices.Overlays, choices.Aliases, choices.Open
	}
	if def != "" {
		v := def
		if overlay, ok := d.Aliases[v]; ok {
			v = overlay
		}
		if len(d.Choices) > 0 && !d.Takes(v) {
			return Decl{}, invalid(line, "default=%s is not one of choices=%s", def, strings.Join(d.Choices, ","))
		}
		if err := checkOverlayName(v); err != nil {
			return Decl{}, invalid(line, "default=%s: %v", def, err)
		}
		d.Default = v
	}
	for _, v := range d.Env {
		if !utils.IsVariableName(v) {
			return Decl{}, invalid(line, "env=%s is not a variable name", v)
		}
	}
	for _, c := range d.Bin {
		if !isBin(c) {
			return Decl{}, invalid(line, "bin=%s is not a command name or an absolute path", c)
		}
	}
	if d.Ranged() {
		if err := (module.Dep{Name: name, Min: lo, Max: hi, Type: d.Type}).CheckRange(); err != nil {
			return Decl{}, invalid(line, "%v", err)
		}
		for _, o := range d.Listed() {
			if !d.InRange(o) {
				return Decl{}, invalid(line, "%s is not a release in %s", o, d.Range())
			}
		}
	}
	return d, nil
}

// isBin reports whether v is a command name, or an absolute path in its shortest form.
func isBin(v string) bool {
	switch {
	case strings.ContainsAny(v, " \t"):
		return false
	case strings.HasPrefix(v, "/"):
		return v != "/" && path.Clean(v) == v
	}
	return !strings.Contains(v, "/")
}

// Ranged reports whether the slot has min= or max=.
func (d Decl) Ranged() bool { return d.Min != "" || d.Max != "" }

// Range is the slot's range as written: "min=2.5", "max=3" or "min=2.5 max=3". Empty when it has none.
func (d Decl) Range() string {
	var parts []string
	if d.Min != "" {
		parts = append(parts, "min="+d.Min)
	}
	if d.Max != "" {
		parts = append(parts, "max="+d.Max)
	}
	return strings.Join(parts, " ")
}

// InRange reports whether overlay is a release the slot's range admits. A slot with no range admits any overlay.
//   - A release has a numbered version, or letters that a min= or max= of the range starts with, so a data overlay or a file is never in a range.
func (d Decl) InRange(overlay string) bool {
	if !d.Ranged() {
		return true
	}
	if module.IsPathDep(overlay) {
		return false
	}
	dep, err := module.ParseDep(overlay)
	if err != nil {
		return false
	}
	bounded := module.Dep{Name: dep.Name, Min: d.Min, Max: d.Max}
	return (module.NumberedVersion(dep.Version) || bounded.LetteredBound()) && bounded.Satisfies(dep.Version)
}

// CheckValue refuses a value a ranged slot cannot take before it resolves: a file, or a name no version of whose family lies in the range.
//   - star/2.7 fits min=2.5, since every 2.7.x is above it. star/2.4 does not. star/2 fits, since 2.5 is a 2.x.
func (d Decl) CheckValue(value string) error {
	if !d.Ranged() {
		return nil
	}
	if module.IsPathDep(value) {
		return fmt.Errorf("slot %q takes a release in %s, and %s is a file", d.Name, d.Range(), value)
	}
	dep, err := module.ParseDep(value)
	if err != nil {
		return fmt.Errorf("slot %q: %s: %w", d.Name, value, err)
	}
	family := dep.Version
	if family == "" {
		return nil
	}
	// in reports whether version is of the family fam, as a #DEP: admits it.
	in := func(fam, version string) bool { return module.Dep{Version: fam}.Satisfies(version) }
	below := d.Min != "" && utils.CompareVersions(family, d.Min) < 0 && !in(family, d.Min)
	above := d.Max != "" && utils.CompareVersions(family, d.Max) > 0 && !in(d.Max, family) && !in(family, d.Max)
	if below || above {
		return fmt.Errorf("slot %q: %s is outside %s", d.Name, value, d.Range())
	}
	return nil
}

// checkAll refuses a slot name written twice and the group rules, after each line has checked.
//   - A name is written once, or once per distro with distro= on every line of it.
func checkAll(decls []Decl, problems []error) ([]Decl, error) {
	seen := map[string][]Decl{}
	kept := decls[:0]
lines:
	for _, d := range decls {
		for _, first := range seen[d.Name] {
			switch {
			case d.Distro == "" && first.Distro == "":
				problems = append(problems, invalid(d.Line, "slot %q is already declared on line %d", d.Name, first.Line))
			case d.Distro == "" || first.Distro == "":
				problems = append(problems, invalid(d.Line, "slot %q has distro= on one of this line and line %d, and needs it on both", d.Name, first.Line))
			case d.Distro == first.Distro:
				problems = append(problems, invalid(d.Line, "slot %q is already declared for %s on line %d", d.Name, d.Distro, first.Line))
			default:
				continue
			}
			continue lines
		}
		seen[d.Name] = append(seen[d.Name], d)
		kept = append(kept, d)
	}
	problems = append(problems, checkGroups(kept)...)
	return kept, errors.Join(problems...)
}

// checkGroups reports the rules that tie the slots of a group together.
func checkGroups(decls []Decl) []error {
	var problems []error
	members := map[string][]Decl{}
	var order []string
	for _, d := range decls {
		if d.Group == "" {
			continue
		}
		if _, ok := members[d.Group]; !ok {
			order = append(order, d.Group)
		}
		members[d.Group] = append(members[d.Group], d)
	}
	for _, group := range order {
		list := members[group]
		fail := func(d Decl, format string, args ...any) {
			problems = append(problems, invalid(d.Line, "group %q: %s", group, fmt.Sprintf(format, args...)))
		}
		if slices.ContainsFunc(decls, func(d Decl) bool { return d.Name == group }) {
			fail(list[0], "the name is also the slot %q", group)
		}
		first := list[0]
		names := slices.Sorted(maps.Keys(first.Aliases))
		var shortDefault string
		for _, d := range list {
			if got := slices.Sorted(maps.Keys(d.Aliases)); !slices.Equal(got, names) {
				fail(d, "slot %q lists the short names %s, but slot %q lists %s", d.Name, strings.Join(got, ","), first.Name, strings.Join(names, ","))
			}
			if (d.Default == "") != (first.Default == "") {
				fail(d, "slots %q and %q must both have a default= or both have none", first.Name, d.Name)
				continue
			}
			if d.Default == "" {
				continue
			}
			short, _ := d.ShortName(d.Default)
			switch {
			case shortDefault == "":
				shortDefault = short
			case short != shortDefault:
				fail(d, "slot %q defaults to %q and slot %q to %q; the defaults must have one short name", d.Name, short, first.Name, shortDefault)
			}
		}
	}
	return problems
}

// checkOverlayName refuses what a slot cannot bind: a bare name, a name that breaks the character rule, a {KEY} token or a `=`, which introduces a short name. A file passes as written.
//   - A slot entry names one overlay in full. A bare name such as samtools names a tool, not an overlay.
func checkOverlayName(v string) error {
	if module.IsPathDep(v) {
		return nil
	}
	if strings.ContainsAny(v, "{}") {
		return errors.New("a {KEY} token is filled by a helper parameter, which a slot does not take")
	}
	if strings.Contains(v, "=") {
		return errors.New("= introduces a short name in choices=, not a version")
	}
	if err := module.CheckName(v, false); err != nil {
		return err
	}
	if !strings.Contains(v, "/") {
		return fmt.Errorf("%q is a bare name, and a slot entry names one overlay in full", v)
	}
	return nil
}

// Takes reports whether overlay is exactly one of the choices. A slot with no choices takes any overlay.
//   - A short name is not an overlay. Bind turns it into its overlay first.
func (d Decl) Takes(overlay string) bool {
	if len(d.Choices) == 0 {
		return true
	}
	overlay = normalize(overlay)
	return slices.ContainsFunc(d.Choices, func(c string) bool { return normalize(c) == overlay })
}

// Complete is the choice a value that is not a choice as written stands for.
//   - The value completes against the choices as module.Complete completes a name: as written, then under distro. A value written under distro also reaches a choice written without it.
//   - It returns the choice as the script writes it.
//   - Of the candidates, the newest a project pins wins, else the newest. pinned may be nil.
//   - A choice also counts as pinned when its name under distro is, as a distro overlay is pinned by its whole name.
func (d Decl) Complete(value, distro string, pinned func(overlay string) bool) (string, bool) {
	want, err := module.ParseDep(value)
	if err != nil || module.IsPathDep(value) {
		return "", false
	}
	// choices maps each choice that is a name to the choice as written.
	choices := map[string]string{}
	for _, c := range d.Choices {
		if !module.IsPathDep(c) {
			choices[module.Normalize(c)] = c
		}
	}
	pool := module.Pool{
		Has: func(dep module.Dep) (bool, error) {
			_, ok := choices[dep.NameVersion()]
			return ok, nil
		},
		Versions: module.HaveFrom(choices),
	}
	type spelling struct {
		dep    module.Dep
		distro string
	}
	spellings := []spelling{{want, distro}}
	if short := module.ShortForm(distro, want.NameVersion()); short != want.NameVersion() {
		if dep, err := module.ParseDep(short); err == nil {
			spellings = append(spellings, spelling{dep: dep})
		}
	}
	admits := []module.Admit{nil}
	if pinned != nil {
		admits = []module.Admit{func(name string) (bool, error) {
			return pinned(choices[name]) || distro != "" && pinned(distro+"/"+choices[name]), nil
		}, nil}
	}
	for _, admit := range admits {
		pool.Admit = admit
		for _, s := range spellings {
			if m, found, err := module.Complete(s.dep, s.distro, pool); err == nil && found {
				return choices[m.Name], true
			}
		}
	}
	return "", false
}

// ShortName is the short name of overlay among the choices. It reports false for an overlay that is not a choice or has none.
func (d Decl) ShortName(overlay string) (string, bool) {
	overlay = normalize(overlay)
	for short, full := range d.Aliases {
		if normalize(full) == overlay {
			return short, true
		}
	}
	return "", false
}

// ChoiceLabels lists the choices as written, a short name first: `mouse=grcm39/genome/gencode`.
func (d Decl) ChoiceLabels() []string {
	short := map[string]string{}
	for name, overlay := range d.Aliases {
		short[overlay] = name
	}
	out := make([]string, len(d.Choices))
	for i, c := range d.Choices {
		out[i] = d.Short(c)
		if name, ok := short[c]; ok {
			out[i] = name + "=" + out[i]
		}
	}
	return out
}

// Covers reports whether name is one of choices or a more specific version of one.
//   - A choice covers the names that extend it by whole parts: grch38/genome/gencode covers grch38/genome/gencode/49 and not grch38/genome/gencode2.
//   - A file is covered only by itself.
func Covers(choices []string, name string) bool {
	name = normalize(name)
	for _, c := range choices {
		c = normalize(c)
		if name == c || strings.HasPrefix(name, c+"/") {
			return true
		}
	}
	return false
}

func normalize(v string) string {
	if module.IsPathDep(v) {
		return v
	}
	return module.Normalize(v)
}
