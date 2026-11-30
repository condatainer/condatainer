package mount

import (
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
)

// RunDep is a run script's #DEP: line: an overlay by name, with min= and max=, or an overlay file.
type RunDep struct {
	Name string        `part:",value"`
	Min  utils.Version `part:"min"`
	Max  utils.Version `part:"max"`
	Line int           `part:",line"`
}

// HelperDep is a helper's #DEP: line. It takes optional=true where a run script's does not.
type HelperDep struct {
	Name     string        `part:",value"`
	Min      utils.Version `part:"min"`
	Max      utils.Version `part:"max"`
	Optional bool          `part:"optional"`
	Line     int           `part:",line"`
}

// DepLine is one overlay a script mounts, named by its #DEP: line.
//   - A name is a utils.Dep, normalized, with its range. A file is kept as written in Path, and Dep is empty.
type DepLine struct {
	Dep      utils.Dep
	Path     string
	Optional bool
	Line     int
}

// Read checks the line and returns the overlay it names.
func (l RunDep) Read() (DepLine, error) {
	return readDep(l.Name, string(l.Min), string(l.Max), l.Line)
}

// Read checks the line and returns the overlay it names.
func (l HelperDep) Read() (DepLine, error) {
	d, err := readDep(l.Name, string(l.Min), string(l.Max), l.Line)
	d.Optional = l.Optional
	return d, err
}

// readDep checks one #DEP: line of a script.
//   - An overlay file is kept as written, and takes no range.
//   - A name follows the character rule and takes no token, since a script has no #PH: to fill one.
//   - A bound outside the version's family, or a floor above the ceiling, admits no version and is refused.
func readDep(name, lo, hi string, line int) (DepLine, error) {
	if utils.IsPathDep(name) {
		if lo != "" || hi != "" {
			return DepLine{}, notation.ErrorAt("#DEP", line, "%s is an overlay file, which takes no min= or max=", name)
		}
		return DepLine{Path: name, Line: line}, nil
	}
	if err := utils.CheckName(name, false); err != nil {
		return DepLine{}, notation.ErrorAt("#DEP", line, "%w", err)
	}
	dep, err := utils.ParseDep(name)
	if err != nil {
		return DepLine{}, notation.ErrorAt("#DEP", line, "%w", err)
	}
	dep.Min, dep.Max = lo, hi
	if err := dep.CheckRange(); err != nil {
		return DepLine{}, notation.ErrorAt("#DEP", line, "%w", err)
	}
	return DepLine{Dep: dep, Line: line}, nil
}

// String is the line as a declaration: a name with its range, or the file as written.
func (d DepLine) String() string {
	if d.Path != "" {
		return d.Path
	}
	return d.Dep.String()
}
