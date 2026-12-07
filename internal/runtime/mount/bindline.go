package mount

import (
	"strings"

	"github.com/condatainer/condatainer/internal/notation"
)

// BindLine is a #BIND: line: one bind, as host[:container[:ro|rw]].
//   - It is read as text, since a path may hold = or a quote.
//   - A $VAR is kept as written. It is filled in where the container starts, so a submitted job fills it in on its node.
type BindLine struct {
	Spec string `part:",text"`
	Line int    `part:",line"`
}

// Read checks the form of the line and returns it as written.
func (l BindLine) Read() (string, error) {
	spec := strings.TrimSpace(l.Spec)
	if spec == "" {
		return "", notation.ErrorAt("#BIND", l.Line, "a bind is required")
	}
	if _, err := ParseVarBind(spec); err != nil {
		return "", notation.ErrorAt("#BIND", l.Line, "%s: %w", spec, err)
	}
	return spec, nil
}
