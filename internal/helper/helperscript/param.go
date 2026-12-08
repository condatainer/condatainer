package helperscript

import (
	"errors"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/runtime/apptainer"
	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/utils"
)

// Param is one #PARAM:: a setting the user of a helper gives, which the script reads as a variable.
type Param struct {
	Name     string
	Export   string        // export=, the variable the script reads; "" when it is the name
	Default  string        // default=, "" when there is none
	Optional bool          // optional=true: the parameter may stay empty
	Values   []string      // values=, the closed menu; nil when any value is taken
	Sort     notation.Sort // sort=, the order values= keeps, which lint reads
	Desc     string        // desc=
	Line     int
}

// Required reports whether the user must give a value: the parameter has no default and may not stay empty.
func (p Param) Required() bool { return p.Default == "" && !p.Optional }

// Variable is the variable the script reads: export=, else the name as written.
func (p Param) Variable() string {
	if p.Export != "" {
		return p.Export
	}
	return p.Name
}

// paramLine is a #PARAM: line.
type paramLine struct {
	Name     string          `part:",value" doc:"the parameter name: letters, digits and underscores, starting with a letter. Case matters"`
	Export   string          `part:"export" doc:"The variable the script reads. Without it, the variable is the name. A variable the job already uses, such as 'CNT_*' or 'SLURM_*', is not taken."`
	Default  string          `part:"default" doc:"The value used when none is given. It is one of 'values=', when those are written."`
	Optional bool            `part:"optional" doc:"The value may stay empty. It takes no 'default='. A parameter with neither must be given."`
	Values   notation.Values `part:"values" doc:"The only values it takes. Without it, any text is taken."`
	Sort     notation.Sort   `part:"sort" doc:"The order the values are written in: 'up' or 'down'."`
	Desc     string          `part:"desc" doc:"Required. What the parameter sets."`
	Line     int             `part:",line"`
}

// readParams checks the #PARAM: lines and returns them in the order written. What did check is returned with the error.
//   - The name follows the name rule and is written once. It is what the user types and what config and history keep, in its exact case.
//   - The variable is export=, else the name. It is a shell variable name, one parameter's only, and not one the helper's job already holds: CondaTainer's, the scheduler's or Apptainer's.
//   - desc= is required.
//   - values= is a closed list: a trailing * is refused, since a parameter is fixed choices or free text, never both.
//   - default= is one of values=. optional=true takes no default=, since a default is never empty.
func readParams(lines []paramLine) ([]Param, error) {
	var out []Param
	var problems []error
	seen := map[string]int{}
	exported := map[string]int{}
	for _, l := range lines {
		p, err := l.read()
		if err == nil {
			if first, dup := seen[p.Name]; dup {
				err = notation.ErrorAt("#PARAM", l.Line, "%s is declared on line %d too", p.Name, first)
			} else if first, dup := exported[p.Variable()]; dup {
				err = notation.ErrorAt("#PARAM", l.Line, "$%s is exported by line %d too", p.Variable(), first)
			}
		}
		if err != nil {
			problems = append(problems, err)
			continue
		}
		seen[p.Name] = p.Line
		exported[p.Variable()] = p.Line
		out = append(out, p)
	}
	return out, errors.Join(problems...)
}

func (l paramLine) read() (Param, error) {
	fail := func(format string, args ...any) (Param, error) {
		return Param{}, notation.ErrorAt("#PARAM", l.Line, format, args...)
	}
	p := Param{Name: l.Name, Export: l.Export, Default: l.Default, Optional: l.Optional, Values: l.Values.Entries, Sort: l.Sort, Desc: l.Desc, Line: l.Line}
	switch {
	case !utils.IsName(l.Name):
		return fail("%q is not a parameter name: letters, digits and underscores, starting with a letter", l.Name)
	case l.Export != "" && !utils.IsVariableName(l.Export):
		return fail("export=%s is not a variable name", l.Export)
	case l.Desc == "":
		return fail("desc= is required on a helper parameter")
	case l.Values.Open:
		return fail("values= is a closed list and takes no *; a parameter without values= takes any value")
	case l.Sort != "" && len(l.Values.Entries) == 0:
		return fail("sort= is the order of values=, which this line does not have")
	case l.Optional && l.Default != "":
		return fail("optional=true cannot have a default=, since a default is never empty")
	case l.Default != "" && len(p.Values) > 0 && !slices.Contains(p.Values, l.Default):
		return fail("default=%s is not one of values=", l.Default)
	}
	if owner := reserved(p.Variable()); owner != "" {
		return fail("%s is reserved for %s", p.Variable(), owner)
	}
	return p, nil
}

// reserved names whose a variable of the helper's job is: "CondaTainer", "the scheduler", "Apptainer", or "" for no one's.
func reserved(name string) string {
	if strings.HasPrefix(name, "CNT_") {
		return "CondaTainer"
	}
	if owner := jobenv.Owner(name); owner != "" {
		return owner
	}
	for _, prefix := range apptainer.EnvPrefixes {
		if strings.HasPrefix(name, prefix) {
			return "Apptainer"
		}
	}
	return ""
}
