package notation

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/utils"
)

var (
	// ErrContinuation is a line that ends in a backslash with no comment line to continue onto.
	ErrContinuation = errors.New("broken line continuation")
	// ErrSyntax is a word the rules refuse: a quote that never closes, text after a closing quote, or a word that follows an option.
	ErrSyntax = errors.New("malformed header")
	// ErrOption is an option that is unknown, written twice, or has no value.
	ErrOption = errors.New("invalid option")
	// ErrValue is a value a built-in field type refuses: a boolean, a whole number, or a list.
	ErrValue = errors.New("invalid value")
	// ErrHeader is a header the reader does not read, or a second line of a header that takes one.
	ErrHeader = errors.New("invalid header")
)

// Error is a problem with one annotation, or with a file when it names no key or line. A caller reads Line to report it in its own words.
type Error struct {
	// File names the file the problem is in. Empty until the file's reader sets it.
	File string
	// Key includes its '#', as "#DEP". Empty for a problem of no one header.
	Key string
	// Line is the 1-based line the annotation starts on, or 0 for a problem of the whole file.
	Line int
	// Option is the option at fault, as "min" or "slot.genome", and empty when the fault is not one option's.
	Option string
	// Err is the problem, without the file, the key or the line.
	Err error
}

// Error is the problem as one line, "file:line: #KEY: problem". A part that is not known is left out.
func (e *Error) Error() string { return e.text(e.Err.Error()) }

func (e *Error) text(problem string) string {
	at := e.File
	switch {
	case e.Line > 0 && at != "":
		at = fmt.Sprintf("%s:%d", at, e.Line)
	case e.Line > 0:
		at = fmt.Sprintf("line %d", e.Line)
	}
	var out []string
	for _, part := range []string{at, e.Key, problem} {
		if part != "" {
			out = append(out, part)
		}
	}
	return strings.Join(out, ": ")
}

// Message is the problem with its key and without the file and the line, for a caller that reports the position its own way.
func (e *Error) Message() string {
	if e.Key == "" {
		return e.Err.Error()
	}
	return e.Key + ": " + e.Err.Error()
}

func (e *Error) Unwrap() error { return e.Err }

// Errorf reports a rule of a reader's own about annotation a, such as a default that is not in its list.
func Errorf(a Annotation, format string, args ...any) error {
	return ErrorAt(a.Key, a.Line, format, args...)
}

// ErrorAt is Errorf for a line already decoded, known by its key and its line number.
func ErrorAt(key string, line int, format string, args ...any) error {
	return &Error{Key: key, Line: line, Err: fmt.Errorf(format, args...)}
}

// FileError is every problem of one file, sorted by line. It prints as a headline and one line for each problem.
type FileError struct {
	File     string
	Problems []*Error
	// Kind is the category errors.Is matches, or nil.
	Kind error
	// brief leaves out what each problem says is accepted, for a file nobody can edit.
	brief bool
}

// InFile gathers problems as those of file, or returns nil when there is none.
//   - Joined errors are taken apart. An error that is not an *Error is a problem of the whole file.
//   - A problem written twice is kept once.
func InFile(file string, problems ...error) error {
	out := &FileError{File: file}
	seen := map[string]bool{}
	var add func(error)
	add = func(err error) {
		var one *Error
		switch e := err.(type) {
		case nil:
			return
		case *Error:
			c := *e
			one = &c
		case *FileError:
			for _, each := range e.Problems {
				add(each)
			}
			return
		case interface{ Unwrap() []error }:
			for _, each := range e.Unwrap() {
				add(each)
			}
			return
		default:
			one = &Error{Err: err}
		}
		one.File = file
		if text := one.Error(); !seen[text] {
			seen[text] = true
			out.Problems = append(out.Problems, one)
		}
	}
	for _, err := range problems {
		add(err)
	}
	if len(out.Problems) == 0 {
		return nil
	}
	slices.SortStableFunc(out.Problems, func(a, b *Error) int { return cmp.Compare(a.Line, b.Line) })
	return out
}

func (f *FileError) Error() string { return "Cannot parse " + f.File + ":\n" + f.Lines() }

// Lines is the problems alone, one on each line.
func (f *FileError) Lines() string {
	out := make([]string, len(f.Problems))
	for i, p := range f.Problems {
		problem := p.Err.Error()
		if f.brief {
			problem = utils.Brief(p.Err)
		}
		out[i] = p.text(problem)
	}
	return strings.Join(out, "\n")
}

func (f *FileError) Unwrap() []error {
	out := make([]error, len(f.Problems))
	for i, p := range f.Problems {
		out[i] = p
	}
	return out
}

func (f *FileError) Is(target error) bool { return f.Kind != nil && target == f.Kind }

// Embedded is the problems err holds as those of a file nobody can edit, named file, without what each says is accepted.
//   - ok is false when err holds no *FileError.
func Embedded(err error, file string) (out *FileError, ok bool) {
	var bad *FileError
	if !errors.As(err, &bad) {
		return nil, false
	}
	out = InFile(file, bad).(*FileError)
	out.Kind, out.brief = bad.Kind, true
	return out, true
}
