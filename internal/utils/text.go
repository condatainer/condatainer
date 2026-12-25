package utils

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// CutText cuts s to width characters, ending in "…" when it was longer.
func CutText(s string, width int) string {
	if utf8.RuneCountInString(s) <= width {
		return s
	}
	if width <= 1 {
		return "…"
	}
	runes := []rune(s)
	return string(runes[:width-1]) + "…"
}

// Count words a number of things, such as "1 pin", "2 overlays" or "3 entries".
func Count(n int, noun string) string {
	if n != 1 {
		stem, ok := strings.CutSuffix(noun, "y")
		if ok && !strings.ContainsAny(stem[max(0, len(stem)-1):], "aeiou") {
			noun = stem + "ies"
		} else {
			noun += "s"
		}
	}
	return fmt.Sprintf("%d %s", n, noun)
}
