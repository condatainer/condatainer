package recipe

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
)

// VarLine is one #VAR: line: a value, and the #PH: values it is for.
type VarLine struct {
	Name  string
	Value string
	// When holds the ranges of each axis the line names. An axis matches one of its ranges, and every axis matches.
	When map[string][]module.Dep
	Line int
}

// matches reports whether the line is for the chosen values.
func (v VarLine) matches(ph map[string]string) bool {
	for axis, ranges := range v.When {
		if !slices.ContainsFunc(ranges, func(r module.Dep) bool { return r.Satisfies(ph[axis]) }) {
			return false
		}
	}
	return true
}

// varLine is a #VAR: line as written.
type varLine struct {
	Name  string            `part:",value" doc:"the var name, written '{{name}}' where its value goes"`
	Value string            `part:"value" doc:"Required. What '{{name}}' is replaced by."`
	PH    map[string]string `part:"ph.*" doc:"The values of one '#PH:' the line is for: a version '3.10', a range '3.11..', '..3.10' or '3.11..3.12', or a list of those."`
	Line  int               `part:",line"`
}

// varKeys are the headers a #VAR: value fills.
var varKeys = []string{"#INPUT", "#ENV", "#TEST"}

// readVar checks one #VAR: line and adds it to VarLines.
//   - The name follows the name rule, and is not the reserved prefix.
//   - value= is required, and follows the character rule of a #PH: value.
//   - Each ph.<axis>= is a list of versions and ranges.
func (rec *Recipe) readVar(line varLine) error {
	fail := func(format string, args ...any) error { return notation.ErrorAt("#VAR", line.Line, format, args...) }
	switch {
	case !utils.IsName(line.Name):
		return fail("%w", utils.Accepting(fmt.Errorf("%q is not a var name", clip(line.Name)), ": letters, digits and underscores, starting with a letter"))
	case line.Name == reservedPH:
		return fail("{%s} is filled when the image is loaded, not at build time", reservedPH)
	case line.Value == "":
		return fail("value= is required")
	}
	if err := module.CheckPart(line.Value); err != nil {
		return fail("value=: %w", err)
	}
	out := VarLine{Name: line.Name, Value: line.Value, Line: line.Line}
	for _, axis := range slices.Sorted(maps.Keys(line.PH)) {
		ranges, err := parseRanges(line.PH[axis])
		if err != nil {
			return fail("ph.%s=: %w", axis, err)
		}
		if out.When == nil {
			out.When = map[string][]module.Dep{}
		}
		out.When[axis] = ranges
	}
	rec.VarLines = append(rec.VarLines, out)
	return nil
}

// parseRanges reads a condition: versions and ranges, separated by commas.
//   - A version admits its family, as a #DEP: version does.
//   - A range is low..high, and either end may be left out. Both ends are included, as min= and max= are.
func parseRanges(text string) ([]module.Dep, error) {
	var out []module.Dep
	for _, item := range strings.Split(text, ",") {
		low, high, ranged := strings.Cut(item, "..")
		if !ranged {
			if err := module.CheckPart(item); err != nil {
				return nil, err
			}
			out = append(out, module.Dep{Version: item})
			continue
		}
		if low == "" && high == "" {
			return nil, errors.New(".. has a version on one side at least")
		}
		for _, end := range []string{low, high} {
			if end == "" {
				continue
			}
			if err := module.CheckPart(end); err != nil {
				return nil, err
			}
		}
		r := module.Dep{Min: low, Max: high}
		if r.CheckRange() != nil {
			return nil, fmt.Errorf("%s admits no version, since %s is above %s", item, low, high)
		}
		out = append(out, r)
	}
	return out, nil
}

// varNames is the name of each var, once, in the order declared.
func (rec *Recipe) varNames() []string {
	var out []string
	for _, v := range rec.VarLines {
		if !slices.Contains(out, v.Name) {
			out = append(out, v.Name)
		}
	}
	return out
}

func (rec *Recipe) linesOf(name string) []VarLine {
	var out []VarLine
	for _, v := range rec.VarLines {
		if v.Name == name {
			out = append(out, v)
		}
	}
	return out
}

// varsFor is the value of each var for the chosen #PH: values. A var with no line for them, or with two, is refused.
//   - Reading the recipe has checked every listed value, so only a value a list ending in * accepts can miss.
func (rec *Recipe) varsFor(ph map[string]string) (map[string]string, error) {
	var out map[string]string
	for _, name := range rec.varNames() {
		var found []VarLine
		for _, v := range rec.linesOf(name) {
			if v.matches(ph) {
				found = append(found, v)
			}
		}
		switch {
		case len(found) == 0:
			return nil, fmt.Errorf("%s: #VAR: %s has no line for %s", rec.Name, name, describeChoice(ph, rec.conditionAxes(name)))
		case len(found) > 1:
			return nil, fmt.Errorf("%s: #VAR: %s has two lines for %s", rec.Name, name, describeChoice(ph, rec.conditionAxes(name)))
		}
		if out == nil {
			out = map[string]string{}
		}
		out[name] = found[0].Value
	}
	return out, nil
}

// conditionAxes is the axes the lines of one var name, sorted.
func (rec *Recipe) conditionAxes(name string) []string {
	var out []string
	for _, v := range rec.linesOf(name) {
		for axis := range v.When {
			if !slices.Contains(out, axis) {
				out = append(out, axis)
			}
		}
	}
	slices.Sort(out)
	return out
}

// describeChoice writes the values of axes as an error names them.
func describeChoice(ph map[string]string, axes []string) string {
	words := make([]string, len(axes))
	for i, axis := range axes {
		words[i] = axis + "=" + ph[axis]
	}
	return strings.Join(words, " ")
}

// varProblems checks #VAR: lines against the #PH: lines.
//   - A recipe with no #PH: takes no #VAR:, since only a template is filled.
//   - A var is not named after an axis, and a condition names an axis.
//   - Every value an architecture offers has exactly one line for each var.
func varProblems(rec *Recipe) []error {
	var out []error
	fail := func(line int, format string, args ...any) {
		out = append(out, notation.ErrorAt("#VAR", line, format, args...))
	}
	if len(rec.VarLines) > 0 && len(rec.Axes) == 0 {
		fail(rec.VarLines[0].Line, "a #VAR: follows a #PH: value, and the recipe has no #PH:")
		return out
	}
	unchecked := map[string]bool{} // the vars with a problem that coverage would only repeat
	for _, v := range rec.VarLines {
		if _, isAxis := rec.Axes[v.Name]; isAxis {
			fail(v.Line, "%s is a #PH: axis too", v.Name)
			unchecked[v.Name] = true
		}
		for _, axis := range slices.Sorted(maps.Keys(v.When)) {
			if _, known := rec.Axes[axis]; !known {
				fail(v.Line, "ph.%s=: no #PH: declares %s", axis, axis)
				unchecked[v.Name] = true
			}
		}
	}
	for _, name := range rec.varNames() {
		if !unchecked[name] {
			if err := rec.coverageProblem(name); err != nil {
				out = append(out, err)
			}
		}
	}
	return out
}

// coverageProblem reports the first listed choice that the lines of name do not give exactly one value.
//   - Only the axes the lines name are combined. A * names no value, so a value it accepts is checked at build.
func (rec *Recipe) coverageProblem(name string) error {
	arches := []string{""}
	if named := rec.axisArches(); len(named) > 0 {
		arches = nil
		for _, arch := range named {
			arches = append(arches, string(arch))
		}
	}
	lines := rec.linesOf(name)
	axes := rec.conditionAxes(name)
	for _, arch := range arches {
		lists := rec.Entry.ForArch(arch).PH
		choices := []map[string]string{{}}
		for _, axis := range axes {
			var next []map[string]string
			for _, choice := range choices {
				for _, value := range lists[axis] {
					if value == "*" {
						continue
					}
					with := maps.Clone(choice)
					with[axis] = value
					next = append(next, with)
				}
			}
			choices = next
		}
		for _, choice := range choices {
			var found []VarLine
			for _, v := range lines {
				if v.matches(choice) {
					found = append(found, v)
				}
			}
			switch {
			case len(found) == 1:
				continue
			case len(found) == 0:
				return notation.ErrorAt("#VAR", lines[0].Line, "%s has no line for %s", name, describeChoice(choice, axes))
			case len(axes) == 0:
				return notation.ErrorAt("#VAR", found[1].Line, "%s is set on line %d too", name, found[0].Line)
			}
			return notation.ErrorAt("#VAR", found[1].Line, "%s has two lines for %s, here and on line %d", name, describeChoice(choice, axes), found[0].Line)
		}
	}
	return nil
}

// unusedVars warns of each var that nothing reads, the sign of a misspelled {{name}}.
//   - It is read by the script, comment lines aside, or by an #INPUT:, #ENV: or #TEST: line.
func (rec *Recipe) unusedVars() []*notation.Error {
	read := [][]byte{utils.StripComments(rec.Text)}
	for _, a := range notation.Scan(rec.Text) {
		if slices.Contains(varKeys, a.Key) {
			read = append(read, []byte(a.Value))
		}
	}
	var out []*notation.Error
	for _, name := range rec.varNames() {
		token := []byte("{{" + name + "}}")
		if !slices.ContainsFunc(read, func(text []byte) bool { return bytes.Contains(text, token) }) {
			out = append(out, &notation.Error{Key: "#VAR", Line: rec.linesOf(name)[0].Line, Err: fmt.Errorf("%s is declared and {{%s}} is never read", name, name)})
		}
	}
	return out
}
