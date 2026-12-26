package cmd

import (
	"errors"
	"testing"
)

func TestSearchRefusesALimitTheServiceDoesNotTake(t *testing.T) {
	t.Cleanup(func() { searchLimit = 100 })
	for _, n := range []int{-3, 0, 1001} {
		searchLimit = n
		if err := runSearch(searchCmd, []string{"samtools"}); !errors.Is(err, errSearchLimit) {
			t.Errorf("limit %d: err = %v, want errSearchLimit", n, err)
		}
	}
}
