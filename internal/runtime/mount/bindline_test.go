package mount

import (
	"errors"
	"strings"
	"testing"
)

// A #BIND: is kept as written, $VAR and all. An empty one, or one that is no bind, is refused.
func TestBindLineReads(t *testing.T) {
	var l BindLine
	if err := decodeLine(t, "#BIND: $SCRATCH/reads:/reads:ro", &l); err != nil {
		t.Fatal(err)
	}
	if got, err := l.Read(); err != nil || got != "$SCRATCH/reads:/reads:ro" {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := (BindLine{Line: 3}).Read(); err == nil || !strings.Contains(err.Error(), "line 3") {
		t.Errorf("an empty bind: err = %v, want it refused on line 3", err)
	}
	if _, err := (BindLine{Spec: "$A:${B:-x}", Line: 4}).Read(); !errors.Is(err, ErrBindVar) || !strings.Contains(err.Error(), "line 4") {
		t.Errorf("a default in a variable: err = %v, want it refused on line 4", err)
	}
}
