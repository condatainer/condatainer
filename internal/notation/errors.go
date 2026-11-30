package notation

import (
	"errors"
	"fmt"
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

// Error is a problem with one annotation. A caller reads Line to report it in its own words.
type Error struct {
	// Key includes its '#', as "#DEP".
	Key string
	// Line is the 1-based line the annotation starts on.
	Line int
	// Option is the option at fault, as "min" or "slot.genome", and empty when the fault is not one option's.
	Option string
	// Err is the problem, without the key or the line.
	Err error
}

func (e *Error) Error() string { return fmt.Sprintf("%s on line %d: %v", e.Key, e.Line, e.Err) }

func (e *Error) Unwrap() error { return e.Err }

// Errorf reports a rule of a reader's own about annotation a, such as a default that is not in its list.
func Errorf(a Annotation, format string, args ...any) error {
	return ErrorAt(a.Key, a.Line, format, args...)
}

// ErrorAt is Errorf for a line already decoded, known by its key and its line number.
func ErrorAt(key string, line int, format string, args ...any) error {
	return &Error{Key: key, Line: line, Err: fmt.Errorf(format, args...)}
}
