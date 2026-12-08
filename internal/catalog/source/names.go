package source

import (
	"errors"
	"slices"

	"github.com/condatainer/condatainer/internal/notation"
)

// oldNames are the deprecated and retired spellings a file writes.
// A file whose #MIN_VERSION: stops this client has none, since its reader reports that alone.
func oldNames(kind Kind, text []byte) []notation.Old {
	if _, _, err := notation.MinVersion(text); err != nil {
		return nil
	}
	return notation.OldSpellings(text, headerOf(kind))
}

// fails reports whether an old spelling is an error at this level.
func (l Level) fails(o notation.Old) bool { return o.Retired || l == LevelDeprecated }

// nameFindings reports each old spelling of a file. One that level does not fail is a warning, which Fix leaves.
func (s *scanned) nameFindings(level Level) []Finding {
	var out []Finding
	for _, o := range oldNames(s.kind, s.text) {
		f := Finding{File: s.display, Line: o.Line, Key: o.Key, Severity: SeverityWarning, Message: o.Message}
		if level.fails(o) {
			f.Severity = SeverityError
		}
		out = append(out, f)
	}
	return out
}

// unrepeated leaves out what a reader says of an old spelling on a line old reports.
func unrepeated(read, old []Finding) []Finding {
	return slices.DeleteFunc(read, func(f Finding) bool {
		if !errors.Is(f.about, notation.ErrRetired) && !errors.Is(f.about, notation.ErrDeprecated) {
			return false
		}
		return slices.ContainsFunc(old, func(o Finding) bool { return o.Line == f.Line })
	})
}

// renamed is text with each old spelling that level fails written as its new one.
func renamed(kind Kind, text []byte, level Level) []byte {
	olds := slices.DeleteFunc(oldNames(kind, text), func(o notation.Old) bool { return !level.fails(o) })
	return notation.Rename(text, olds)
}
