package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A refusal is about what was typed, never about the lock.
func TestProjectPinRefusalsNameWhatWasTyped(t *testing.T) {
	root := newProject(t)
	if err := os.WriteFile(filepath.Join(root, "env.img"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for want, args := range map[string][]string{
		"no file at src/none.sqf":                    {"./src/none.sqf"},
		"env.img is writable":                        {"./env.img"},
		"star/2.7.11b has no installed build abcdef": {"star/2.7.11b", "abcdef"},
	} {
		_, err := run(t, append([]string{"project", "pin"}, args...)...)
		if err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("pin %v: err = %v, want %q", args, err, want)
		}
	}
}
