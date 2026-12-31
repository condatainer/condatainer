package model

import "testing"

func TestExcludeNodesAcceptsHostNamesOnly(t *testing.T) {
	for name, ok := range map[string]bool{"node-01": true, "n1.example.org": true, "a b": false, "a;rm": false, "-x": false, `"q"`: false} {
		if got := ValidateNodeName(name) == nil; got != ok {
			t.Errorf("validateNodeName(%q) accepted = %v, want %v", name, got, ok)
		}
	}
}
