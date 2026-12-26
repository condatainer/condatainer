// Package source checks the files of a source for its author.
package source

import (
	"errors"
	"fmt"
	"github.com/condatainer/condatainer/internal/utils/choice"
	"strings"
)

// Kind is the kind of file a reader reads.
type Kind string

const (
	KindBuild  Kind = "build"
	KindRun    Kind = "run"
	KindHelper Kind = "helper"
)

var (
	// ErrKind is a kind of file that a command does not take.
	ErrKind = errors.New("invalid kind")
	// ErrNeedsKind is a file outside recipes/ and helpers/, which has no kind until one is given.
	ErrNeedsKind = errors.New("the kind of the file is not known")
	// ErrNoSource is a folder with no recipes/ or helpers/ in it or above it.
	ErrNoSource = errors.New("not a source")
	// ErrNoPath is a path that names nothing.
	ErrNoPath = errors.New("no such file or folder")
	// ErrNoFiles is a source, or a folder in one, that offers no script yet.
	ErrNoFiles = errors.New("no recipe or helper script")
)

// Level says which old names fail a check, and which Fix renames.
type Level string

const (
	LevelRetired    Level = "retired"    // a retired name; a deprecated one is a warning
	LevelDeprecated Level = "deprecated" // a deprecated name too
)

// Levels are the values --level takes.
var Levels = choice.Of(LevelRetired, LevelDeprecated)

// Severity says whether a finding fails the check.
type Severity string

const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
)

// Finding is one problem of a file: where it is, which header, and what is wrong.
type Finding struct {
	File     string
	Line     int // 0 for a problem of the whole file
	Key      string
	Severity Severity
	Message  string
	about    error // what a reader returned
}

// String is the finding as "file:line: severity: #KEY: problem". A part that is not known is left out.
func (f Finding) String() string {
	at := f.File
	if f.Line > 0 {
		at = fmt.Sprintf("%s:%d", at, f.Line)
	}
	parts := []string{at}
	for _, p := range []string{string(f.Severity), f.Key, f.Message} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, ": ")
}

// Result is what a check read and found.
type Result struct {
	Checked  int // the files read
	Findings []Finding
	Changed  []string // the files Fix wrote, as a finding names a file
}

// Errors counts the findings that fail the check.
func (r Result) Errors() int {
	n := 0
	for _, f := range r.Findings {
		if f.Severity == SeverityError {
			n++
		}
	}
	return n
}
