package mount

import (
	"slices"
	"testing"
)

// Overlays come back in the order their header lines are written, whichever list each came from.
func TestInHeaderOrder(t *testing.T) {
	got := InHeaderOrder([]Placed{{Line: 6, Path: "r-build-essential.sqf"}, {Line: 4, Path: "r.sqf"}, {Line: 2, Path: "base.sqf"},
		{Line: 5, Path: ""}, {Line: 4, Path: "r-extra.sqf"}})
	want := []string{"base.sqf", "r.sqf", "r-extra.sqf", "r-build-essential.sqf"}
	if !slices.Equal(got, want) {
		t.Errorf("InHeaderOrder = %v, want %v", got, want)
	}
	if got := InHeaderOrder(nil); len(got) != 0 {
		t.Errorf("InHeaderOrder(nil) = %v", got)
	}
}
