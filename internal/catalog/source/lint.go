package source

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/registry"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/runtime/runscript"
)

// Lint reads each file the paths name with the reader of its kind, and reports every problem.
//   - kind is for a file outside recipes/ and helpers/, and for a folder with no source around it.
//   - level says whether a deprecated name is an error or a warning. A retired one is always an error.
//   - What a reader warns of is a finding of severity warning, so nothing is printed.
//   - A source root is also checked across its recipes: two of them may not build one module.
//   - A file that cannot be read fails the whole check. A file that does not parse is a finding.
func Lint(paths []string, kind Kind, level Level) (Result, error) {
	files, err := collect(paths, kind, []Kind{KindBuild, KindRun, KindHelper})
	if err != nil {
		return Result{}, err
	}
	_, res, err := scan(files, level)
	return res, err
}

// scanned is a file read by its reader: its text, and what the reader made of it.
type scanned struct {
	file
	text   []byte
	recipe *recipe.Recipe // a build recipe that read
	desc   string         // a helper's #DESC:
	min    string         // a helper's #MIN_VERSION:
}

// scan reads each file and reports every problem, across files too.
func scan(files []file, level Level) ([]scanned, Result, error) {
	res := Result{Checked: len(files)}
	built := map[string]string{}
	out := make([]scanned, 0, len(files))
	for _, f := range files {
		text, err := os.ReadFile(f.path)
		if err != nil {
			return nil, Result{}, err
		}
		s := scanned{file: f, text: text}
		found, mod := s.lint(level)
		out = append(out, s)
		res.Findings = append(res.Findings, found...)
		if mod.name == "" {
			continue
		}
		if first, dup := built[mod.name]; dup {
			res.Findings = append(res.Findings, Finding{File: f.display, Line: mod.line, Key: mod.key, Severity: SeverityError,
				Message: fmt.Sprintf("module %s is also built by %s", mod.name, first)})
			continue
		}
		built[mod.name] = f.display
	}
	return out, res, nil
}

// target is the module a recipe builds, and the header that names it.
type target struct {
	name string
	key  string
	line int
}

// lint is the findings of one file, in line order, and the module it builds.
func (s *scanned) lint(level Level) ([]Finding, target) {
	var found []Finding
	var mod target
	var notes notation.Notes
	var failed error
	switch s.kind {
	case KindBuild:
		rec, warned, err := recipe.Check(s.name, s.text)
		notes = warned
		if err == nil {
			err = rec.CheckBuildable()
			mod = moduleOf(rec)
		}
		failed = err
		if rec != nil {
			found = append(found, recipeSorts(s.display, rec)...)
			found = append(found, s.depFindings(rec)...)
			if err == nil {
				s.recipe = rec
				found = append(found, s.tagFindings(rec)...)
			}
		}
		if line := otherThanBash(s.text); line != "" && !strings.HasSuffix(s.name, ".def") {
			found = append(found, Finding{File: s.display, Line: 1, Severity: SeverityWarning,
				Message: "a build runs this script with bash, whatever " + line + " says"})
		}
	case KindHelper:
		h, warned, err := helperscript.Check(s.display, s.text)
		notes, failed = warned, err
		found = append(found, paramSorts(s.display, h.Params)...)
		found = append(found, slotSorts(s.display, h.Slots)...)
		s.desc, s.min = h.Desc, h.MinVersion
	case KindRun:
		h, warned, err := runscript.Check(s.display, s.text)
		notes, failed = warned, err
		found = append(found, slotSorts(s.display, h.Slots)...)
	}
	// A command refuses a helper or a run script by its first line, before any reader sees the file.
	if s.kind != KindBuild {
		if err := notation.CheckShebang(s.text); err != nil {
			found = append(found, Finding{File: s.display, Line: 1, Severity: SeverityError, Message: err.Error()})
		}
	}
	found = append(found, s.minimumFindings()...)
	found = append(found, lostWraps(s.display, s.text)...)
	old := s.nameFindings(level)
	read := append(problems(s.display, failed), noted(s.display, notes)...)
	found = append(append(found, old...), unrepeated(read, old)...)
	slices.SortStableFunc(found, func(a, b Finding) int { return cmp.Compare(a.Line, b.Line) })
	if mod.name != "" {
		mod.line = lineOf(s.text, mod.key)
	}
	return found, mod
}

// otherThanBash returns a script's #! line when it names a program that is not bash, itself or through env, and "" otherwise.
func otherThanBash(text []byte) string {
	first, _, _ := strings.Cut(string(text), "\n")
	line, ok := strings.CutPrefix(strings.TrimSpace(first), "#!")
	if !ok {
		return ""
	}
	words := strings.Fields(line)
	if len(words) > 0 && path.Base(words[0]) == "env" {
		words = slices.DeleteFunc(words[1:], func(w string) bool { return strings.HasPrefix(w, "-") })
	}
	if len(words) == 0 || path.Base(words[0]) == "bash" {
		return ""
	}
	return "#!" + line
}

// depFindings is what the build of a recipe would refuse of its #DEP: lines.
//   - A file named on its own, with no #TARGET:, no #TYPE: and no .def, has no path to take its type from, so the build decides.
func (s *scanned) depFindings(rec *recipe.Recipe) []Finding {
	if !s.counted && rec.TargetTemplate == "" && rec.DeclaredType == "" && !strings.HasSuffix(s.name, ".def") {
		return nil
	}
	err := recipe.CheckDeps(moduleOf(rec).name, rec.Type, rec.Deps)
	if err == nil {
		return nil
	}
	errs := []error{err}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		errs = joined.Unwrap()
	}
	out := make([]Finding, len(errs))
	for i, e := range errs {
		out[i] = Finding{File: s.display, Line: lineOf(s.text, "#DEP"), Key: "#DEP", Severity: SeverityError, Message: e.Error()}
	}
	return out
}

// tagFindings reports the first module name of a recipe that no registry tag can hold.
//   - Each placeholder is tried at every value it lists, beside the longest value of the others, and the longest name goes first.
//   - A file named on its own, with no #TARGET:, has no path to take its name from, so it is passed over.
func (s *scanned) tagFindings(rec *recipe.Recipe) []Finding {
	if !s.counted && rec.TargetTemplate == "" {
		return nil
	}
	mod := moduleOf(rec)
	values, longest := map[string][]string{}, map[string]string{}
	for axis, axisLines := range rec.Axes {
		for _, l := range axisLines {
			for _, v := range l.Values {
				if v == "*" {
					continue
				}
				values[axis] = append(values[axis], v)
				if len(v) > len(longest[axis]) {
					longest[axis] = v
				}
			}
		}
	}
	template := recipe.NewTemplate(mod.name)
	names := []map[string]string{longest}
	for _, axis := range template.Names() {
		for _, v := range values[axis] {
			vars := maps.Clone(longest)
			vars[axis] = v
			names = append(names, vars)
		}
	}
	for _, vars := range names {
		name, err := template.Fill(vars)
		if err != nil {
			return nil // a placeholder with no #PH: is the reader's problem
		}
		if err := registry.CheckTags(name); err != nil {
			return []Finding{{File: s.display, Line: lineOf(s.text, mod.key), Key: mod.key, Severity: SeverityError, Message: err.Error()}}
		}
	}
	return nil
}

// lostWraps warns of each header whose note ends in a backslash with a comment line below it.
func lostWraps(file string, text []byte) []Finding {
	var out []Finding
	for _, a := range notation.NoteWraps(text) {
		out = append(out, Finding{File: file, Line: a.Line, Key: a.Key, Severity: SeverityWarning,
			Message: fmt.Sprintf(`a \ after ## does not wrap, so line %d is read as a comment`, a.Line+1)})
	}
	return out
}

// moduleOf is the module a recipe builds: its #TARGET:, or the name its path gives.
func moduleOf(rec *recipe.Recipe) target {
	if rec.TargetTemplate != "" {
		return target{name: rec.TargetTemplate, key: "#TARGET"}
	}
	return target{name: rec.Name}
}

func lineOf(text []byte, key string) int {
	if key == "" {
		return 0
	}
	for _, a := range notation.Scan(text) {
		if a.Key == key {
			return a.Line
		}
	}
	return 0
}

// problems turns what a reader returned into findings: each problem of a file, or the one error of the whole file.
func problems(file string, err error) []Finding {
	if err == nil {
		return nil
	}
	var bad *notation.FileError
	if !errors.As(err, &bad) {
		return []Finding{{File: file, Severity: SeverityError, Message: err.Error()}}
	}
	out := make([]Finding, len(bad.Problems))
	for i, p := range bad.Problems {
		out[i] = Finding{File: file, Line: p.Line, Key: p.Key, Severity: SeverityError, Message: p.Err.Error(), about: p.Err}
	}
	return out
}

// noted turns what a reader warns of into findings.
func noted(file string, notes notation.Notes) []Finding {
	var out []Finding
	for _, l := range notes.Ignored {
		out = append(out, Finding{File: file, Line: l.Line, Severity: SeverityWarning, Message: l.Text})
	}
	for _, w := range notes.Warnings {
		out = append(out, Finding{File: file, Line: w.Line, Key: w.Key, Severity: SeverityWarning, Message: w.Err.Error(), about: w.Err})
	}
	return out
}

// outOfOrder is the finding for a list that breaks the sort= its line declares.
func outOfOrder(file string, line int, key, option string, sort notation.Sort, entries []string) []Finding {
	i := sort.OutOfOrder(entries)
	if i < 0 {
		return nil
	}
	return []Finding{{File: file, Line: line, Key: key, Severity: SeverityError,
		Message: fmt.Sprintf("%s= is not in sort=%s order: %s follows %s", option, sort, entries[i], entries[i-1])}}
}

func recipeSorts(file string, rec *recipe.Recipe) []Finding {
	var out []Finding
	for _, name := range slices.Sorted(maps.Keys(rec.Axes)) {
		for _, axis := range rec.Axes[name] {
			out = append(out, outOfOrder(file, axis.Line, "#PH", "values", axis.Sort, axis.Values)...)
		}
	}
	return out
}

func paramSorts(file string, params []helperscript.Param) []Finding {
	var out []Finding
	for _, p := range params {
		out = append(out, outOfOrder(file, p.Line, "#PARAM", "values", p.Sort, p.Values)...)
	}
	return out
}

func slotSorts(file string, slots []mount.Decl) []Finding {
	var out []Finding
	for _, d := range slots {
		out = append(out, outOfOrder(file, d.Line, "#SLOT", "choices", d.Sort, d.Choices)...)
	}
	return out
}
