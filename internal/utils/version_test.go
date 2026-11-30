package utils

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"
)

// versionCases are the rows of testdata/versions.json, grouped by the rule they pin. The cnt scripts that order versions check themselves against the same file.
type versionCases []struct {
	Rule  string `json:"rule"`
	Cases []struct {
		A    string `json:"a"`
		B    string `json:"b"`
		Want int    `json:"want"`
	} `json:"cases"`
}

// CompareVersions gives every case its sign, and the opposite sign with the arguments swapped.
func TestCompareVersions(t *testing.T) {
	data, err := os.ReadFile("testdata/versions.json")
	if err != nil {
		t.Fatal(err)
	}
	var groups versionCases
	if err := json.Unmarshal(data, &groups); err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		for _, c := range g.Cases {
			if got := CompareVersions(c.A, c.B); got != c.Want {
				t.Errorf("%s\n  CompareVersions(%q, %q) = %d, want %d", g.Rule, c.A, c.B, got, c.Want)
			}
			if got := CompareVersions(c.B, c.A); got != -c.Want {
				t.Errorf("%s\n  CompareVersions(%q, %q) = %d, want %d (antisymmetry)", g.Rule, c.B, c.A, got, -c.Want)
			}
		}
	}
}

// TestPreReleaseLadder pins the full ordering of one release's pre-releases.
func TestPreReleaseLadder(t *testing.T) {
	ladder := []string{"1.1.0-alpha", "1.1.0-beta", "1.1.0-rc1", "1.1.0-rc2", "1.1.0"}
	shuffled := []string{"1.1.0-rc2", "1.1.0", "1.1.0-alpha", "1.1.0-rc1", "1.1.0-beta"}
	slices.SortFunc(shuffled, CompareVersions)
	if !slices.Equal(shuffled, ladder) {
		t.Errorf("ascending = %v, want %v", shuffled, ladder)
	}
}

func TestSortVersionsDescending(t *testing.T) {
	tests := []struct {
		name  string
		input []string
		want  []string
	}{
		{"integers", []string{"22", "26", "23", "25", "24"}, []string{"26", "25", "24", "23", "22"}},
		{"semver", []string{"2.7.11a", "2.7.11b", "2.7.10"}, []string{"2.7.11b", "2.7.11a", "2.7.10"}},
		{"semver-mixed-suffix", []string{"2.7.9a", "2.7.11b", "2.7.10"}, []string{"2.7.11b", "2.7.10", "2.7.9a"}},
		{"mixed", []string{"101", "75", "151"}, []string{"151", "101", "75"}},
		{"single", []string{"1.0"}, []string{"1.0"}},
		{"empty", []string{}, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SortVersionsDescending(tt.input)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("SortVersionsDescending(%v) = %v; want %v", tt.input, got, tt.want)
			}
		})
	}
}
