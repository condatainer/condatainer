package utils

import "testing"

func TestCount(t *testing.T) {
	for want, got := range map[string]string{
		"0 pins":         Count(0, "pin"),
		"1 pin":          Count(1, "pin"),
		"2 pins":         Count(2, "pin"),
		"1 dependency":   Count(1, "dependency"),
		"3 dependencies": Count(3, "dependency"),
		"2 overlays":     Count(2, "overlay"),
	} {
		if got != want {
			t.Errorf("Count = %q, want %q", got, want)
		}
	}
}
