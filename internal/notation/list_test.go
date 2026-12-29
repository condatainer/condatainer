package notation

import (
	"strings"
	"testing"
)

func TestFoldRanges(t *testing.T) {
	for values, want := range map[string]string{
		"50,49,48,47":       "50..47",
		"1,2,3,5,6":         "1..3,5,6",
		"3,2,1,2,3":         "3..1,2,3",
		"4,3":               "4,3",
		"01,02,03":          "01,02,03",
		"2.3,2.2,2.1":       "2.3,2.2,2.1",
		"M36,31,30,29,28,*": "M36,31..28,*",
	} {
		if got := strings.Join(FoldRanges(strings.Split(values, ",")), ","); got != want {
			t.Errorf("FoldRanges(%s) = %s, want %s", values, got, want)
		}
	}
}
