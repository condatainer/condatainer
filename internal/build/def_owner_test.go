package build

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// An entry of another user is listed once, as its path in the image, without what it holds.
func TestForeignEntries(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"run/other/inner", "etc"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := foreignEntries(root, os.Getuid()); err != nil || len(got) != 0 {
		t.Errorf("own entries = %q, %v, want none", got, err)
	}
	if got, err := foreignEntries(root, os.Getuid()+1); err != nil || !slices.Equal(got, []string{"/etc", "/run"}) {
		t.Errorf("entries of another user = %q, %v, want /etc and /run", got, err)
	}
}
