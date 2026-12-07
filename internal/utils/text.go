package utils

import "unicode/utf8"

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
