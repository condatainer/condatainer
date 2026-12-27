package source

import (
	"bytes"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/lifecycle"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/runtime/runscript"
)

// headerOf is the struct the header block of a file of kind decodes into, whose tables say what was added when.
var headerOf = func(kind Kind) any {
	switch kind {
	case KindHelper:
		return helperscript.HeaderStruct()
	case KindRun:
		return runscript.HeaderStruct()
	}
	return recipe.HeaderStruct()
}

// shortMinimum is the #MIN_VERSION: of a file that writes something newer than it asks for.
//   - have is the value written, or "". need is the release to write.
//   - A value that does not read, or one above this client, is the reader's to report.
//   - A helper's new header does not count, since an older client skips it. A renamed one does.
func shortMinimum(kind Kind, text []byte) (have, need string, short bool) {
	have, _, err := notation.MinVersion(text)
	if err != nil {
		return "", "", false
	}
	need = notation.NewestAddition(text, headerOf(kind), kind == KindHelper)
	return have, need, need != "" && !lifecycle.Covers(have, need)
}

// minimumFindings reports a #MIN_VERSION: that is missing or too low, and each header of a helper that a client it allows would skip.
func (s *scanned) minimumFindings() []Finding {
	var out []Finding
	if have, _, err := notation.MinVersion(s.text); err == nil && s.kind == KindHelper {
		for _, h := range notation.AddedHeaders(s.text, headerOf(s.kind)) {
			if !lifecycle.Covers(have, h.Release) {
				out = append(out, Finding{File: s.display, Line: h.Line, Key: h.Key, Severity: SeverityWarning,
					Message: fmt.Sprintf("is new in %s, and an older client skips it", h.Release)})
			}
		}
	}
	have, need, short := shortMinimum(s.kind, s.text)
	if !short {
		return out
	}
	f := Finding{File: s.display, Line: lineOf(s.text, notation.MinVersionKey), Key: notation.MinVersionKey, Severity: SeverityError}
	line := notation.MinVersionKey + ": " + need
	f.Message = "is missing; write " + line
	if have != "" {
		f.Message = fmt.Sprintf("%s is too low; write %s", have, line)
	}
	return append(out, f)
}

// Fix renames the old names level covers and writes the #MIN_VERSION: each file then needs, then checks as Lint does.
// Result.Changed lists the files written.
func Fix(paths []string, kind Kind, level Level) (Result, error) {
	files, err := collect(paths, kind, []Kind{KindBuild, KindRun, KindHelper})
	if err != nil {
		return Result{}, err
	}
	var changed []string
	for _, f := range files {
		text, err := os.ReadFile(f.path)
		if err != nil {
			return Result{}, err
		}
		fixed := renamed(f.kind, text, level)
		if _, need, short := shortMinimum(f.kind, fixed); short {
			fixed = setMinimum(fixed, need)
		}
		if bytes.Equal(fixed, text) {
			continue
		}
		if err := rewrite(f.path, text, fixed); err != nil {
			return Result{}, fmt.Errorf("%s: %w", f.display, err)
		}
		changed = append(changed, f.display)
	}
	_, res, err := scan(files, level)
	res.Changed = changed
	return res, err
}

// setMinimum is text with release as its #MIN_VERSION:, first in the header block, so an older client reads it before anything it does not know.
//   - It goes after the shebang. A line already there keeps its note and moves up.
//   - The file keeps its line endings.
func setMinimum(text []byte, release string) []byte {
	lines := strings.Split(string(text), "\n")
	line := notation.MinVersionKey + ": " + release
	for _, h := range notation.Layouts(lines) {
		if h.Key != notation.MinVersionKey {
			continue
		}
		if _, _, note, err := notation.Pieces(h.Rest); err == nil && note != "" {
			line += "  " + strings.TrimSpace(note)
		}
		lines = slices.Delete(lines, h.First, h.Last+1)
		break
	}
	if strings.HasSuffix(lines[0], "\r") {
		line += "\r"
	}
	at := 0
	if strings.HasPrefix(lines[0], "#!") {
		at = 1
	}
	return []byte(strings.Join(slices.Insert(lines, at, line), "\n"))
}
