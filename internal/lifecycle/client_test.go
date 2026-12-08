package lifecycle

import "testing"

func TestAgainst(t *testing.T) {
	old := Client
	t.Cleanup(func() { Client = old })
	for _, tc := range []struct {
		client, min string
		want        Standing
	}{
		{"1.1.0", "1.2.0", Below},
		{"1.2.0", "1.2.0", Meets},
		{"1.2.3", "1.2", Meets},
		{"1.10.0", "1.9", Meets},
		{"1.2.0-rc1", "1.2.0", Meets},
		{"1.1.0-rc1", "1.2.0", Below},
		{"1.1.0+abc123-dirty", "1.2.0", BelowLocal},
		{"1.2.0-rc1+abc123", "1.2.0", Meets},
		{"", "9.0", Meets},
	} {
		Client = tc.client
		if got := Against(tc.min); got != tc.want {
			t.Errorf("client %q against %q = %d, want %d", tc.client, tc.min, got, tc.want)
		}
	}
}

func TestIsMinimum(t *testing.T) {
	for v, want := range map[string]bool{
		"1.2.0": true, "1.2": true, "2": true,
		"v1.2.0": false, "1.2.0-rc1": false, "1.2.0+abc": false, ">=1.2": false, "1.": false, "latest": false, "": false,
	} {
		if got := IsMinimum(v); got != want {
			t.Errorf("IsMinimum(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestCovers(t *testing.T) {
	for _, tc := range []struct {
		min, need string
		want      bool
	}{
		{"1.2", "1.2.0", true},
		{"1.2.0", "1.2", true},
		{"1.3", "1.2.1", true},
		{"1.2", "1.2.1", false},
		{"1.1.0", "1.2.0", false},
		{"", "1.2.0", false},
	} {
		if got := Covers(tc.min, tc.need); got != tc.want {
			t.Errorf("Covers(%q, %q) = %v", tc.min, tc.need, got)
		}
	}
}
