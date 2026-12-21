// Package recipe reads one build recipe file: its headers, the checks across them, its #TARGET: template and its expansion.
//
// It never fetches, never resolves a name and never builds, so every reader of a recipe, an embedded one included, can import it.
package recipe

import (
	"embed"
	"errors"
	"io"
	"io/fs"
	"strings"
	"sync"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/catalog/source/autoupdate"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/scheduler/jobrequest"
	"github.com/condatainer/condatainer/internal/utils"
)

// ErrInvalid reports a recipe that does not read, or that declares something its type may not.
var ErrInvalid = errors.New("invalid recipe")

// Recipe is an Entry plus everything only reading the file can tell.
type Recipe struct {
	Entry
	Env    []EnvVar
	Inputs []Input  // #INPUT: declarations, in order
	Tests  []string // #TEST: commands, in order, with their shell quoting as written
	// VarLines are the #VAR: lines of a template, and Vars the value each name has in an expanded variant.
	VarLines []VarLine
	Vars     map[string]string
	// Resources are #NCPU:, #MEM:, #TIME: and #GPU:, which the scheduler compares with the native directives.
	Resources jobrequest.Resources
	// License is #LICENSE: as written — an SPDX expression, kept verbatim and
	// never parsed. Deriving redistribution permission from a licence
	// expression is a judgement a tool gets wrong in the permissive direction,
	// and that direction cannot be taken back, so this documents and decides
	// nothing. Redistribute is the decision.
	License string
	// Redistribute is #REDISTRIBUTE: lower-cased, "" when the recipe did not
	// answer. The reader refuses anything but yes or no; Redistributable reads it
	// as the tri-state the answer actually is.
	Redistribute string
	// DeclaredType is #TYPE: lower-cased and verbatim, "" when the recipe did
	// not declare one. Type holds what DeriveType made of it, which for anything
	// but app or data is the default from the name and file format, so this is
	// kept for the reader to refuse the declaration rather than let it read as silence.
	DeclaredType string
	// Text is the recipe as fetched, tokens and all. It is what an artifact
	// embeds and what a rebuild starts from.
	Text []byte
	// Rendered is Text with a template's placeholders substituted — what the
	// build runs. Empty for a recipe that is not a template.
	Rendered []byte
}

// Redistributable reports the recipe's #REDISTRIBUTE: answer, or nil when it did not answer.
//   - Three states, not two: an absent declaration is a different fact from a considered "no" and defaults by the artifact's type.
//   - A caller that flattens nil to false refuses everything nobody has annotated yet.
func (r *Recipe) Redistributable() *bool {
	switch r.Redistribute {
	case "yes":
		yes := true
		return &yes
	case "no":
		no := false
		return &no
	}
	return nil
}

// Script returns the bytes to execute: the rendered copy for an expanded
// template, the recipe itself otherwise.
func (r *Recipe) Script() []byte {
	if len(r.Rendered) > 0 {
		return r.Rendered
	}
	return r.Text
}

// Key is the index key of the recipe at path: the path under recipes/, without .def.
func Key(path string) string {
	return strings.TrimPrefix(strings.TrimSuffix(path, ".def"), "recipes/")
}

// Parse reads a recipe's headers and body. path is relative to the source
// root and carries what the file cannot: the module name, and whether it is a
// .def. A leading recipes/ is optional, so an index path and a bare module path
// both work.
func Parse(path string, r io.Reader) (*Recipe, error) {
	text, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	rec, notes, err := Check(path, text)
	notes.Print(path)
	return rec, err
}

// Check is Parse that returns what Parse warns of, and prints nothing.
func Check(path string, text []byte) (*Recipe, notation.Notes, error) {
	var notes notation.Notes
	isDef := strings.HasSuffix(path, ".def")
	rec := &Recipe{Text: text}
	rec.Path = path
	rec.Name = Key(path)

	// A recipe for a newer client reports that alone, since its other problems are likely the newer notation.
	min, newer, err := notation.MinVersion(text)
	if err != nil {
		bad := notation.InFile(path, err).(*notation.FileError)
		bad.Kind = ErrInvalid
		return nil, notes, bad
	}
	if newer != nil {
		notes.Warnings = append(notes.Warnings, newer)
	}
	rec.MinVersion = min

	var h buildHeader
	notes.Ignored = notation.StrayLines(notation.Stray(text, buildKeys()...))
	warns, headerErr := notation.DecodeHeader(text, &h)
	notes.Warnings = append(notes.Warnings, warns...)
	problems := []error{headerErr, rec.readHeader(h)}
	// A check across lines is left out when a line it reads did not, so one mistake is not reported twice.
	failed := failedKeys(problems)

	if !failed["#INPUT"] {
		rec.Arch, err = deriveArch(rec.Inputs)
		// An OS image is never noarch, so a definition's noarch files restrict nothing. Nor is a script that runs micromamba: its packages are for the machine it builds on.
		if rec.Noarch() && (isDef || utils.UsesMicromamba(text)) {
			rec.Arch = nil
		}
		problems = append(problems, err)
		if err == nil && !failed["#PH"] {
			problems = append(problems, rec.phArch())
		}
	}
	rec.IsTemplate = isTemplateTarget(rec.TargetTemplate)
	for _, env := range rec.Env {
		rec.EnvNames = append(rec.EnvNames, env.Key)
	}
	rec.Type = DeriveType(rec.Name, rec.TargetTemplate, isDef, rec.DeclaredType)
	if rec.Type != DeriveType(rec.Name, rec.TargetTemplate, isDef, "") {
		rec.TypeOverride = rec.Type
	}
	axesRead := !failed["#PH"] && !failed["#TARGET"]
	problems = append(problems, rec.problems(isDef, axesRead, !failed["#VAR"])...)
	if bad, ok := notation.InFile(path, problems...).(*notation.FileError); ok {
		bad.Kind = ErrInvalid
		return nil, notes, bad
	}
	notes.Warnings = append(notes.Warnings, rec.unusedVars()...)
	return rec, notes, nil
}

// failedKeys is the keys the problems name.
func failedKeys(problems []error) map[string]bool {
	out := map[string]bool{}
	if bad, ok := notation.InFile("", problems...).(*notation.FileError); ok {
		for _, p := range bad.Problems {
			out[p.Key] = true
		}
	}
	return out
}

// buildHeader is every header a build recipe accepts, one field for each key. Any other header is refused.
type buildHeader struct {
	MinVersion   string      `key:"#MIN_VERSION" doc:"The oldest CondaTainer release that reads the file, such as '1.2.0'."` // read by notation.MinVersion before the rest
	Type         string      `key:"#TYPE" doc:"The type of a script recipe: 'app' or 'data'. Without it, a name of three or more parts is 'data', and a shorter one is 'app'. A '.def' recipe is always 'os'."`
	Desc         string      `key:"#DESC" doc:"A one-line summary."`
	URL          string      `key:"#URL" doc:"The homepage."`
	License      string      `key:"#LICENSE" doc:"The license as an SPDX expression, such as 'MIT'."`
	Redistribute string      `key:"#REDISTRIBUTE" doc:"Whether the overlay may be published to a public registry: 'yes' or 'no'."`
	Target       string      `key:"#TARGET" doc:"The name the recipe builds, such as 'samtools/1.22'. A template puts each of its placeholders in it."`
	Deps         []recipeDep `key:"#DEP" doc:"An overlay the build needs. Only a data recipe takes it."`
	Env          []envLine   `key:"#ENV" doc:"An environment variable the overlay sets when it is mounted."`
	Inputs       []inputLine `key:"#INPUT" doc:"A file fetched before the build, which the script, or the '%post' of a '.def' recipe, reads at '$CNT_BUILD_INPUT_<name>'."`
	PH           []phAxis    `key:"#PH" doc:"A placeholder of a template and the values it takes. Each '{{name}}' in the file is replaced by the chosen value."`
	Vars         []varLine   `key:"#VAR" doc:"A value that follows a '#PH:' value. '{{name}}' is replaced by it in the script, '#INPUT:', '#ENV:' and '#TEST:'."`
	Tests        []testLine  `key:"#TEST" doc:"A shell command that checks the finished build. A command that fails stops the build. A '.def' recipe does not take it."`
	jobrequest.Resources
	autoupdate.UpdateHeader `notation:"ignore"`
}

// buildKeys are the headers a build recipe accepts. One after the header block is reported, not dropped silently.
// It is worked out at the first read, after every table of the package is declared.
var buildKeys = sync.OnceValue(func() []string { return notation.Keys(buildHeader{}) })

// HeaderStruct is the struct the header block of a build recipe decodes into, for what lists the names it reads.
func HeaderStruct() any { return buildHeader{} }

//go:embed examples
var examples embed.FS

// Examples holds the example files of a recipe, under examples/.
func Examples() fs.FS { return examples }

// FileKind names the kind of file this struct reads, for a refusal.
func (buildHeader) FileKind() string { return "build recipe" }

// readHeader checks each decoded line by its own rules and records it, reporting every problem.
func (rec *Recipe) readHeader(h buildHeader) error {
	rec.DeclaredType = strings.ToLower(strings.TrimSpace(h.Type))
	rec.Description, rec.URL, rec.License, rec.TargetTemplate = h.Desc, h.URL, h.License, h.Target
	rec.Redistribute = strings.ToLower(strings.TrimSpace(h.Redistribute))
	rec.Resources = h.Resources

	var errs []error
	for _, line := range h.Deps {
		dep, err := readDep(line)
		errs = append(errs, err)
		if err == nil {
			rec.Deps = append(rec.Deps, dep.String())
		}
	}
	envLines := map[string]int{}
	for _, line := range h.Env {
		env, err := readEnv(line, envLines)
		errs = append(errs, err)
		if err == nil {
			rec.Env = append(rec.Env, env)
		}
	}
	for _, line := range h.Inputs {
		src, err := readInput(line)
		errs = append(errs, err)
		if err == nil {
			rec.Inputs = append(rec.Inputs, src)
		}
	}
	for _, axis := range h.PH {
		errs = append(errs, rec.readPH(axis))
	}
	for _, line := range h.Vars {
		errs = append(errs, rec.readVar(line))
	}
	for _, test := range h.Tests {
		if cmd := strings.TrimSpace(test.Cmd); cmd != "" {
			rec.Tests = append(rec.Tests, cmd)
		} else {
			errs = append(errs, notation.ErrorAt("#TEST", test.Line, "a test command is required"))
		}
	}
	return errors.Join(errs...)
}

// testLine is a #TEST: line: one shell command, with its quoting as written.
type testLine struct {
	Cmd  string `part:",text"`
	Line int    `part:",line"`
}

// recipeDep is a build recipe's #DEP: line: a module name, and min= and max= for the lowest and highest versions it admits.
type recipeDep struct {
	Name module.Name    `part:",value" doc:"a module name, such as 'samtools/1.22'. A version may be partial: 'samtools/1' admits any 1.x"`
	Min  module.Version `part:"min" doc:"The lowest version it admits."`
	Max  module.Version `part:"max" doc:"The highest version it admits."`
	Line int            `part:",line"`
}

// readDep checks one #DEP: line and returns the dependency it names.
//   - A bound outside the version's family, or a floor above the ceiling, admits no version and is refused.
//   - A version that is a token takes no range: its #PH: list already says which versions it is.
func readDep(line recipeDep) (module.Dep, error) {
	dep, err := module.ParseDep(string(line.Name))
	if err != nil {
		return module.Dep{}, notation.ErrorAt("#DEP", line.Line, "%w", err)
	}
	dep.Min, dep.Max = string(line.Min), string(line.Max)
	if isTemplateTarget(dep.Version) && dep.Ranged() {
		return module.Dep{}, notation.ErrorAt("#DEP", line.Line, "%s is filled from #PH:, which takes no min= or max=", dep.Version)
	}
	if err := dep.CheckRange(); err != nil {
		return module.Dep{}, notation.ErrorAt("#DEP", line.Line, "%w", err)
	}
	return dep, nil
}

// DeriveType reports the type of a recipe from its module name and file format.
//   - A source's layout puts both in the recipe's path: recipes/<name> for a script, recipes/<name>.def for a definition. A template's name is its #TARGET:.
//   - A .def is always os. A script takes #TYPE: when it declares app or data, else data at three or more name parts, else app.
func DeriveType(name, target string, isDef bool, declared string) artifact.Type {
	if isDef {
		return artifact.TypeOS
	}
	switch artifact.Type(declared) {
	case artifact.TypeApp, artifact.TypeData:
		return artifact.Type(declared)
	}
	path := target
	if path == "" {
		path = name
	}
	if strings.Count(path, "/") >= 2 {
		return artifact.TypeData
	}
	return artifact.TypeApp
}
