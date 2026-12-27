package recipe

import (
	"fmt"
	"maps"
	"slices"

	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
)

// phAxis is a #PH: line: one axis of a template's name, the values it takes, and the machines the list is for.
type phAxis struct {
	Name    string          `part:",value" doc:"the placeholder name, written '{{name}}' where its value goes"`
	Values  notation.Values `part:"values" doc:"Required. The values it takes. A range such as '47..49' counts through the numbers, and a last '*' accepts other values."`
	Default string          `part:"default" doc:"One of the values."`
	Arch    Arches          `part:"arch" doc:"The machines the list is for: 'amd64' and 'arm64'."`
	Sort    notation.Sort   `part:"sort" doc:"The order the values are written in: 'up' or 'down'."`
	Line    int             `part:",line"`
}

// readPH checks one #PH: line and adds it to Axes.
//   - The name follows the name rule, and is not the reserved prefix.
//   - values= is required. Each value follows the character rule of a name's part, since it fills a token.
//   - default= is one of the values.
//   - arch= is amd64 and arm64. An axis repeats only for other architectures, so two of its lines never share one, and a line without arch= stands alone.
//   - sort= is kept and its order is not checked, since order changes nothing that is built or resolved.
func (rec *Recipe) readPH(axis phAxis) error {
	fail := func(format string, args ...any) error { return notation.ErrorAt("#PH", axis.Line, format, args...) }
	switch {
	case !utils.IsName(axis.Name):
		return fail("%w", utils.Accepting(fmt.Errorf("%q is not an axis name", clip(axis.Name)), ": letters, digits and underscores, starting with a letter"))
	case axis.Name == reservedPH:
		return fail("{%s} is filled when the image is loaded, not at build time", reservedPH)
	case len(axis.Values.Entries) == 0:
		return fail("values= is required")
	case axis.Default != "" && !slices.Contains(axis.Values.Entries, axis.Default):
		return fail("default=%s is not one of the values", axis.Default)
	case slices.Contains(axis.Arch, ArchNoarch):
		return fail("arch= is amd64 and arm64; a list for every machine is written without arch=")
	}
	for _, other := range rec.Axes[axis.Name] {
		switch {
		case len(other.Arch) == 0 && len(axis.Arch) == 0:
			return fail("%s is declared on line %d too", axis.Name, other.Line)
		case len(other.Arch) == 0 || len(axis.Arch) == 0:
			return fail("%s is declared on line %d too; a line without arch= is for every machine, so it stands alone", axis.Name, other.Line)
		}
		for _, arch := range axis.Arch {
			if slices.Contains(other.Arch, arch) {
				return fail("%s is declared for %s on line %d too", axis.Name, arch, other.Line)
			}
		}
	}
	for _, v := range axis.Values.Entries {
		if err := module.CheckPart(v); err != nil {
			return fail("values=: %w", err)
		}
	}
	values := axis.Values.Entries
	if axis.Values.Open {
		values = append(values, "*")
	}
	if rec.Axes == nil {
		rec.Axes = map[string][]AxisLine{}
	}
	rec.Axes[axis.Name] = append(rec.Axes[axis.Name], AxisLine{Arch: axis.Arch, Values: values, Default: axis.Default, Sort: axis.Sort, Line: axis.Line})
	return nil
}

// phArch checks the #PH: lines written with arch= against where the recipe builds.
//   - arch= on #PH: says which machines can build each version, and says nothing about the content.
//   - With #INPUT: lines, those decide where it builds, and each #PH: architecture is one they build for. A noarch recipe builds on every machine.
//   - Without, or when a definition's lines are all noarch, the #PH: lines decide: the recipe builds on every architecture they name.
//   - An axis written with arch= has a line for every architecture the recipe builds for.
func (rec *Recipe) phArch() error {
	basis := "the #INPUT: lines build for"
	if named := rec.axisArches(); len(rec.Arch) == 0 && len(named) > 0 {
		rec.Arch = named
		basis = "another #PH: line is written for"
	}
	builds := rec.Arch
	if rec.Noarch() {
		builds = []Arch{ArchAMD64, ArchARM64}
	}
	for _, name := range slices.Sorted(maps.Keys(rec.Axes)) {
		lines := rec.Axes[name]
		if len(lines[0].Arch) == 0 {
			continue
		}
		for _, line := range lines {
			for _, arch := range line.Arch {
				if !slices.Contains(builds, arch) {
					return notation.ErrorAt("#PH", line.Line, "%s is for %s, and no #INPUT: line builds for it", name, arch)
				}
			}
		}
		for _, arch := range builds {
			if !slices.ContainsFunc(lines, func(l AxisLine) bool { return l.For(string(arch)) }) {
				return notation.ErrorAt("#PH", lines[0].Line, "%s has no line for %s, which %s", name, arch, basis)
			}
		}
	}
	return nil
}

// placeholderProblems checks #TARGET: and #PH: against each other, once for every machine's lists.
//   - A problem of one axis is on its #PH: line, and any other on the #TARGET: line.
func placeholderProblems(rec *Recipe) []error {
	arches := []string{""}
	if named := rec.axisArches(); len(named) > 0 {
		arches = nil
		for _, arch := range named {
			arches = append(arches, string(arch))
		}
	}
	var out []error
	for _, arch := range arches {
		ph := rec.Entry.ForArch(arch).PH
		for _, problem := range validateTemplate(rec.TargetTemplate, ph) {
			line := lineOf(rec.Text, problem.key)
			if lines := rec.Axes[problem.axis]; len(lines) > 0 {
				line = lines[0].Line
			}
			out = append(out, notation.ErrorAt(problem.key, line, "%s", problem.text))
		}
	}
	return out
}

// clip shortens a word quoted in an error. A line in the wrong form can make its whole value list the first word.
func clip(word string) string {
	const most = 30
	if runes := []rune(word); len(runes) > most {
		return string(runes[:most]) + "..."
	}
	return word
}
