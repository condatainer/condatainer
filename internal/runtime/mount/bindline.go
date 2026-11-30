package mount

import (
	"strings"

	"github.com/condatainer/condatainer/internal/notation"
)

// BindLine is a #BIND: line: one host path bound into the container, as host or host:container, with Apptainer's options after.
//   - It is read as text, since a path may hold = or a quote.
//   - A $VAR is kept as written. It is expanded where the container starts, so a submitted job expands it on its node.
type BindLine struct {
	Spec string `part:",text"`
	Line int    `part:",line"`
}

// Read checks the line and returns its bind.
func (l BindLine) Read() (string, error) {
	spec := strings.TrimSpace(l.Spec)
	if spec == "" {
		return "", notation.ErrorAt("#BIND", l.Line, "a bind is required")
	}
	return spec, nil
}
