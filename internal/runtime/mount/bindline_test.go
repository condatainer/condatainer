package mount

import (
	"strings"
	"testing"
)

// A #BIND: is kept as written, $VAR and all, and an empty one is refused.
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
}
