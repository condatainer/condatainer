package mount

import (
	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
)

// RunDep is a run script's #DEP: line: an overlay by name, with min=, max= and type=, or an overlay file.
type RunDep struct {
	Name string         `part:",value" doc:"a module name such as 'samtools/1.22', or the path of an overlay file, which takes no option. A tool or OS version may be partial: 'samtools/1' takes the newest installed 1.x. A data overlay is named in full."`
	Min  module.Version `part:"min" doc:"The lowest version it admits."`
	Max  module.Version `part:"max" doc:"The highest version it admits. 'max=1.25' includes 1.25.3."`
	Type module.Type    `part:"type" doc:"The type the overlay must have: 'os', 'app' or 'data'. 'data' takes no 'min=' or 'max='."`
	Line int            `part:",line"`
}

// HelperDep is a helper's #DEP: line. It takes optional=true where a run script's does not.
type HelperDep struct {
	Name     string         `part:",value" doc:"a module name such as 'igv/2.19.7'. A tool or OS version may be partial: 'igv/2.19' takes the newest installed 2.19.x, and 'code-server' the newest of any version. A data overlay is named in full."`
	Min      module.Version `part:"min" doc:"The lowest version it admits."`
	Max      module.Version `part:"max" doc:"The highest version it admits. 'max=1.25' includes 1.25.3."`
	Type     module.Type    `part:"type" doc:"The type the overlay must have: 'os', 'app' or 'data'. 'data' takes no 'min=' or 'max='."`
	Optional bool           `part:"optional" doc:"Mount the overlay only when it is installed. Nothing is built for it."`
	Line     int            `part:",line"`
}

// DepLine is one overlay a script mounts, named by its #DEP: line.
//   - A name is a module.Dep, normalized, with its range and type. A file is kept as written in Path, and Dep is empty.
type DepLine struct {
	Dep      module.Dep
	Path     string
	Optional bool
	Line     int
}

// Read checks the line and returns the overlay it names.
func (l RunDep) Read() (DepLine, error) {
	return readDep(l.Name, string(l.Min), string(l.Max), l.Type, l.Line)
}

// Read checks the line and returns the overlay it names.
func (l HelperDep) Read() (DepLine, error) {
	d, err := readDep(l.Name, string(l.Min), string(l.Max), l.Type, l.Line)
	d.Optional = l.Optional
	return d, err
}

// readDep checks one #DEP: line of a script.
//   - An overlay file is kept as written, and takes no range and no type.
//   - A name follows the character rule and takes no token, since a script has no #PH: to fill one.
//   - A bound outside the version's family, or a floor above the ceiling, admits no version and is refused, and so is a range with type=data.
func readDep(name, lo, hi string, typ module.Type, line int) (DepLine, error) {
	if module.IsPathDep(name) {
		if lo != "" || hi != "" || typ != "" {
			return DepLine{}, notation.ErrorAt("#DEP", line, "%s is an overlay file, which takes no min=, max= or type=", name)
		}
		return DepLine{Path: name, Line: line}, nil
	}
	if err := module.CheckName(name, false); err != nil {
		return DepLine{}, notation.ErrorAt("#DEP", line, "%w", err)
	}
	dep, err := module.ParseDep(name)
	if err != nil {
		return DepLine{}, notation.ErrorAt("#DEP", line, "%w", err)
	}
	dep.Min, dep.Max, dep.Type = lo, hi, artifact.Type(typ)
	if err := dep.CheckRange(); err != nil {
		return DepLine{}, notation.ErrorAt("#DEP", line, "%w", err)
	}
	return DepLine{Dep: dep, Line: line}, nil
}

// String is the line as a declaration: a name with its range and type, or the file as written.
func (d DepLine) String() string {
	if d.Path != "" {
		return d.Path
	}
	return d.Dep.String()
}
