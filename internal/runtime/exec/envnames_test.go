package exec

import (
	"slices"
	"testing"
)

func TestEnvNamesDropsValues(t *testing.T) {
	got := envNames([]string{"TOKEN=hunter2", "EMPTY=", "BARE"})
	if want := []string{"TOKEN", "EMPTY", "BARE"}; !slices.Equal(got, want) {
		t.Errorf("envNames = %v, want %v", got, want)
	}
}
