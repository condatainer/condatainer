// Package source checks the files of a source for its author.
package source

import (
	"errors"
	"fmt"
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
	// ErrKind is a kind that is not build, run or helper.
	ErrKind = errors.New("invalid kind")
	// ErrNeedsKind is a file outside recipes/ and helpers/, which has no kind until one is given.
	ErrNeedsKind = errors.New("the kind of the file is not known")
	// ErrNoSource is a folder with no recipes/ or helpers/ in it or above it.
	ErrNoSource = errors.New("not a source")
	// ErrLevel is a level that is not retired or deprecated.
	ErrLevel = errors.New("invalid level")
)

// ParseKind reads the value of --kind. An empty value is no kind.
func ParseKind(s string) (Kind, error) {
	switch k := Kind(s); k {
	case "", KindBuild, KindRun, KindHelper:
		return k, nil
	}
	return "", fmt.Errorf("%w: %q is not build, run or helper", ErrKind, s)
}

// Level says which old names fail a check, and which Fix renames.
type Level string

const (
	LevelRetired    Level = "retired"    // a retired name; a deprecated one is a warning
	LevelDeprecated Level = "deprecated" // a deprecated name too
)

// ParseLevel reads the value of --level.
func ParseLevel(s string) (Level, error) {
	switch l := Level(s); l {
	case LevelRetired, LevelDeprecated:
		return l, nil
	}
	return "", fmt.Errorf("%w: %q is not retired or deprecated", ErrLevel, s)
}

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
