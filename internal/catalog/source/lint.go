package source

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/runtime/runscript"
)

// Lint reads each file the paths name with the reader of its kind, and reports every problem.
//   - kind is for a file outside recipes/ and helpers/, and for a folder with no source around it.
//   - A source root is also checked across its recipes: two of them may not build one module.
//   - A file that cannot be read fails the whole check. A file that does not parse is a finding.
func Lint(paths []string, kind Kind) (Result, error) {
	files, err := collect(paths, kind, []Kind{KindBuild, KindRun, KindHelper})
	if err != nil {
		return Result{}, err
	}
	_, res, err := scan(files)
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
func scan(files []file) ([]scanned, Result, error) {
	res := Result{Checked: len(files)}
	built := map[string]string{}
	out := make([]scanned, 0, len(files))
	for _, f := range files {
		text, err := os.ReadFile(f.path)
		if err != nil {
			return nil, Result{}, err
		}
		s := scanned{file: f, text: text}
		found, mod := s.lint()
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

func (s *scanned) lint() ([]Finding, target) {
	var found []Finding
	var mod target
	switch s.kind {
	case KindBuild:
		rec, err := recipe.Parse(s.name, bytes.NewReader(s.text))
		if err == nil {
			err = rec.CheckBuildable()
			mod = moduleOf(rec)
		}
		found = append(found, problems(s.display, err)...)
		if rec != nil {
			found = append(found, recipeSorts(s.display, rec)...)
			if err == nil {
				s.recipe = rec
			}
		}
	case KindHelper:
		h, err := helperscript.Parse(s.display, s.text)
		found = append(found, problems(s.display, err)...)
		found = append(found, paramSorts(s.display, h.Params)...)
		found = append(found, slotSorts(s.display, h.Slots)...)
		s.desc, s.min = h.Desc, h.MinVersion
	case KindRun:
		h, err := runscript.Parse(s.display, s.text)
		found = append(found, problems(s.display, err)...)
		found = append(found, slotSorts(s.display, h.Slots)...)
	}
	found = append(found, s.minimumFindings()...)
	if mod.name != "" {
		mod.line = lineOf(s.text, mod.key)
	}
	return found, mod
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
		out[i] = Finding{File: file, Line: p.Line, Key: p.Key, Severity: SeverityError, Message: p.Err.Error()}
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
