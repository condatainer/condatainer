package helperscript

import (
	"errors"
	"regexp"
	"strings"

	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
)

// Package is one #ENV_PACKAGE:: a conda package the helper's writable environment overlay must hold.
type Package struct {
	Spec   string // the package as written, with its channel when one is given: python, conda-forge::r-base
	Name   string // the package's name, without its channel, which the check compares
	Min    string // min=, the lowest version the helper runs with; "" for none
	Max    string // max=, the highest, with its own family: max=4 admits 4.2
	Prompt string // prompt=, the question that asks the version when the overlay is created; "" asks nothing
	Pin    bool   // pin=true: the installed version is pinned in the overlay
	Line   int
}

// Admits reports whether an installed version is in the range min= and max= give, which #DEP: ranges follow too.
func (p Package) Admits(version string) bool {
	return module.Dep{Min: p.Min, Max: p.Max}.Satisfies(version)
}

// packageLine is an #ENV_PACKAGE: line.
type packageLine struct {
	Spec   string `part:",value" doc:"a package name without a version, with an optional channel, such as 'conda-forge::r-base'"`
	Min    string `part:"min" doc:"The lowest version the helper runs with."`
	Max    string `part:"max" doc:"The highest version the helper runs with. 'max=4' includes 4.2."`
	Prompt string `part:"prompt" doc:"A question that asks which version to install."`
	Pin    bool   `part:"pin" doc:"Pin the installed version when the overlay is created, so a later install does not move it."`
	Line   int    `part:",line"`
}

// condaPackage is a conda package name, with an optional channel before it.
var condaPackage = regexp.MustCompile(`^(?:[A-Za-z0-9_.\-/]+::)?([A-Za-z0-9_.\-]+)$`)

// condaVersion is a conda version: letters, digits, dots and underscores, a local + part and an epoch !.
var condaVersion = regexp.MustCompile(`^[A-Za-z0-9_.+!]+$`)

// readPackages checks the #ENV_PACKAGE: lines and returns them in the order written. What did check is returned with the error.
//   - The value is a package name, with an optional channel:: before it, and each package is named once.
//   - It takes no version in the name. A version is chosen when the overlay is created, by prompt= or by the user.
//   - min= and max= are the range the helper runs with, checked against the version installed. A floor above the ceiling is refused.
func readPackages(lines []packageLine) ([]Package, error) {
	var out []Package
	var problems []error
	seen := map[string]int{}
	for _, l := range lines {
		pkg, err := l.read()
		if err == nil {
			if first, dup := seen[pkg.Name]; dup {
				err = notation.ErrorAt("#ENV_PACKAGE", l.Line, "%s is declared on line %d too", pkg.Name, first)
			}
		}
		if err != nil {
			problems = append(problems, err)
			continue
		}
		seen[pkg.Name] = pkg.Line
		out = append(out, pkg)
	}
	return out, errors.Join(problems...)
}

func (l packageLine) read() (Package, error) {
	m := condaPackage.FindStringSubmatch(l.Spec)
	if m == nil {
		return Package{}, notation.ErrorAt("#ENV_PACKAGE", l.Line, "%q is not a package name: a name, with an optional channel:: before it, and no version", l.Spec)
	}
	for _, bound := range []struct{ key, value string }{{"min", l.Min}, {"max", l.Max}} {
		if bound.value != "" && !condaVersion.MatchString(bound.value) {
			return Package{}, notation.ErrorAt("#ENV_PACKAGE", l.Line, "%s=%s is not a version", bound.key, bound.value)
		}
	}
	if err := (module.Dep{Min: l.Min, Max: l.Max}).CheckRange(); err != nil {
		return Package{}, notation.ErrorAt("#ENV_PACKAGE", l.Line, "%w", err)
	}
	return Package{Spec: l.Spec, Name: strings.ToLower(m[1]), Min: l.Min, Max: l.Max, Prompt: l.Prompt, Pin: l.Pin, Line: l.Line}, nil
}
