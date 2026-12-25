package cmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A chown that changes nothing is an error, never a success.
func TestOverlayChownFailsWhenItChangesNothing(t *testing.T) {
	if _, err := exec.LookPath("debugfs"); err != nil {
		t.Skip("debugfs not available")
	}
	junk := filepath.Join(t.TempDir(), "junk.img")
	text := filepath.Join(t.TempDir(), "notes.txt")
	for _, path := range []string{junk, text} {
		if err := os.WriteFile(path, make([]byte, 8192), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	chownCmd.SetContext(context.Background())
	for _, path := range []string{junk, text, filepath.Join(t.TempDir(), "missing.img")} {
		if err := runOverlayChown(chownCmd, []string{path}); err == nil {
			t.Errorf("%s: no error", filepath.Base(path))
		}
	}
}
