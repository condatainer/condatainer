package helper

import (
	"errors"

	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/utils"
)

// DepLine is one #DEP: line.
type DepLine struct {
	// Name is the module name, normalized, or an overlay path as written. A {KEY} token survives.
	Name string
	// Optional is set by `optional=true`.
	Optional bool
	// Line is the 1-based line the declaration was written on.
	Line int
}

// DependencyLines returns the #DEP: lines in the order written, deduplicated by name. The reader names the options it accepts.
//   - A name is normalized, and a path is kept as written. A {KEY} token survives, for a reader that fills it.
//   - A name written twice keeps its first place, and is required when any of its lines is.
//   - A line whose options are refused is left out, and its error is returned with the lines that did read.
func DependencyLines(annotations []utils.Annotation, accepts ...string) ([]DepLine, error) {
	var lines []DepLine
	var problems []error
	index := map[string]int{}
	for _, a := range utils.SelectAnnotations(annotations, "#DEP") {
		name, opts, err := utils.SplitOptions(a, accepts...)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		if name == "" {
			continue
		}
		if !module.IsPathDep(name) {
			name = module.Normalize(name)
		}
		optional := opts.Bool(utils.OptionOptional)
		if i, seen := index[name]; seen {
			lines[i].Optional = lines[i].Optional && optional
			continue
		}
		index[name] = len(lines)
		lines = append(lines, DepLine{Name: name, Optional: optional, Line: a.Line})
	}
	return lines, errors.Join(problems...)
}

// RequiredNames returns the names of the lines that are not optional, in order.
func RequiredNames(lines []DepLine) []string { return namesWhere(lines, false) }

// OptionalNames returns the names of the optional lines, in order.
func OptionalNames(lines []DepLine) []string { return namesWhere(lines, true) }

func namesWhere(lines []DepLine, optional bool) []string {
	names := []string{}
	for _, l := range lines {
		if l.Optional == optional {
			names = append(names, l.Name)
		}
	}
	return names
}
