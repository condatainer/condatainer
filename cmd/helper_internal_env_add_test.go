package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/image/ext3"
	"github.com/condatainer/condatainer/internal/image/tool"
)

// A helper job adds a variable to the .env of its overlay. A word that sets nothing is refused before anything is written.
func TestHelperEnvAddWritesTheEnvFile(t *testing.T) {
	if err := tool.CheckDependencies([]string{"dd", "mke2fs", "debugfs"}); err != nil {
		t.Skip(err)
	}
	img := filepath.Join(t.TempDir(), "env.img")
	if err := ext3.CreateDirectly(context.Background(), &ext3.CreateOptions{Path: img, SizeMB: 16, UID: os.Getuid(), GID: os.Getgid(), Profile: ext3.ProfileSmall, Sparse: true, Quiet: true}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"R_LIBS_USER", "1X=a"} {
		if err := runHelperEnvAdd(helperEnvAddCmd, []string{img, "OK=1", bad}); err == nil {
			t.Errorf("%s was taken", bad)
		}
	}
	if _, err := os.Stat(img + ".env"); err == nil {
		t.Error("a refused line left a .env")
	}
	if err := runHelperEnvAdd(helperEnvAddCmd, []string{img, "R_LIBS_USER=/cnt_pkg/R/%v  ## R packages"}); err != nil {
		t.Fatal(err)
	}
	if text, _ := os.ReadFile(img + ".env"); string(text) != "R_LIBS_USER=/cnt_pkg/R/%v  ## R packages\n" {
		t.Errorf(".env = %q", text)
	}
}
