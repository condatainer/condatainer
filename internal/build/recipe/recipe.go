// Package recipe reads one build recipe file: its headers, the checks across them, its #TARGET: template and its expansion.
//
// It never fetches, never resolves a name and never builds, so every reader of a recipe, an embedded one included, can import it.
package recipe

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
)

// ErrInvalid reports a recipe that does not read, or that declares something its type may not.
var ErrInvalid = errors.New("invalid recipe")

// Recipe is an Entry plus everything only reading the file can tell.
type Recipe struct {
	Entry
	Env        []EnvVar
	Sources    []Source // #SOURCE: declarations, in order
	Tests      []string // #TEST: commands, in order, with their shell quoting as written
	Directives []string // #SBATCH / #PBS / #BSUB, verbatim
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

	isDef := strings.HasSuffix(path, ".def")
	rec := &Recipe{Text: text}
	rec.Path = path
	rec.Name = Key(path)

	var h buildHeader
	notation.WarnStray(path, notation.Stray(text, buildKeys...))
	rec.Directives = scanDirectives(text)
	if err := notation.DecodeHeader(text, &h, passedRecipeKeys...); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalid, path, err)
	}
	if err := rec.readHeader(h); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalid, path, err)
	}

	if rec.Arch, err = deriveArch(rec.Sources); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalid, path, err)
	}
	if err := rec.phArch(); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalid, path, err)
	}
	rec.IsTemplate = isTemplateTarget(rec.TargetTemplate)
	for _, env := range rec.Env {
		rec.EnvNames = append(rec.EnvNames, env.Key)
	}
	rec.Type = DeriveType(rec.Name, rec.TargetTemplate, isDef, rec.DeclaredType)
	if rec.Type != DeriveType(rec.Name, rec.TargetTemplate, isDef, "") {
		rec.TypeOverride = rec.Type
	}
	if problems := rec.problems(isDef); len(problems) > 0 {
		return nil, fmt.Errorf("%w: %s: %s", ErrInvalid, path, strings.Join(problems, "; "))
	}
	return rec, nil
}

// buildHeader is every header a build recipe reads, one field for each key.
type buildHeader struct {
	Type         string       `key:"#TYPE"`
	Desc         string       `key:"#DESC"`
	URL          string       `key:"#URL"`
	License      string       `key:"#LICENSE"`
	Redistribute string       `key:"#REDISTRIBUTE"`
	Target       string       `key:"#TARGET"`
	Deps         []recipeDep  `key:"#DEP"`
	Env          []envLine    `key:"#ENV"`
	Sources      []sourceLine `key:"#SOURCE"`
	PH           []phAxis     `key:"#PH"`
	Tests        []testLine   `key:"#TEST"`
}

// buildKeys are the headers a build recipe reads. One after the header block is reported, not dropped silently.
var buildKeys = notation.Keys(buildHeader{})

// passedRecipeKeys are the headers a build recipe carries for another reader, which Parse passes over.
//   - The scheduler reads the resource headers from the same file in its own pass.
//   - cnt's updater reads #AUTOUPDATE:, and nothing in this client does.
//   - Any other header is refused, so a typo or a header of another kind of file is never dropped silently.
var passedRecipeKeys = []string{"#NCPU", "#MEM", "#TIME", "#GPU", "#AUTOUPDATE"}

// readHeader checks each decoded line by its own rules and records it, reporting every problem.
func (rec *Recipe) readHeader(h buildHeader) error {
	rec.DeclaredType = strings.ToLower(strings.TrimSpace(h.Type))
	rec.Description, rec.URL, rec.License, rec.TargetTemplate = h.Desc, h.URL, h.License, h.Target
	rec.Redistribute = strings.ToLower(strings.TrimSpace(h.Redistribute))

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
	for _, line := range h.Sources {
		src, err := readSource(line)
		errs = append(errs, err)
		if err == nil {
			rec.Sources = append(rec.Sources, src)
		}
	}
	for _, axis := range h.PH {
		errs = append(errs, rec.readPH(axis))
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
	Name module.Name    `part:",value"`
	Min  module.Version `part:"min"`
	Max  module.Version `part:"max"`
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

// scanDirectives returns every scheduler directive line of the header block, verbatim.
//   - These are not annotations: `#SBATCH --time=01:00:00` has no `#KEY: value` shape, and cutting it on the first colon would split the value.
//   - They are matched by prefix and handed to the scheduler packages to parse.
func scanDirectives(text []byte) []string {
	var out []string
	lines := strings.Split(string(text), "\n")
	for _, line := range lines[:utils.HeaderEnd(lines)] {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		switch {
		case strings.HasPrefix(line, "#SBATCH"),
			strings.HasPrefix(line, "#PBS"),
			strings.HasPrefix(line, "#BSUB"):
			out = append(out, line)
		}
	}
	return out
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
