package utils

import (
	"errors"
	"fmt"
	"strings"
)

// Refuse is a problem of category kind: errors.Is matches kind, and the text is the detail alone.
func Refuse(kind error, format string, args ...any) error {
	return &refusal{kind: kind, err: fmt.Errorf(format, args...)}
}

type refusal struct{ kind, err error }

func (r *refusal) Error() string        { return r.err.Error() }
func (r *refusal) Unwrap() error        { return r.err }
func (r *refusal) Is(target error) bool { return target == r.kind }

// Accepting is err followed by rest, which says what is accepted instead, with its own separator. Brief leaves rest out.
func Accepting(err error, rest string) error { return &accepting{err: err, rest: rest} }

type accepting struct {
	err  error
	rest string
}

func (a *accepting) Error() string { return a.err.Error() + a.rest }
func (a *accepting) Unwrap() error { return a.err }

// Brief is the text of err without what it says is accepted, for a reader of a file nobody can edit.
func Brief(err error) string {
	var a *accepting
	if !errors.As(err, &a) {
		return err.Error()
	}
	return strings.Replace(err.Error(), a.rest, "", 1)
}
