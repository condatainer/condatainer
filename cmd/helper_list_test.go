package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/config"
)

// helperListOutput is what `helper list` prints for the directories, with --layer when layer is set.
func helperListOutput(t *testing.T, layer string, dirs ...string) (string, error) {
	t.Helper()
	savedDirs, savedLayer := config.GlobalDataPaths.HelperScriptsDirs, helperLayer
	t.Cleanup(func() { config.GlobalDataPaths.HelperScriptsDirs, helperLayer = savedDirs, savedLayer })
	config.GlobalDataPaths.HelperScriptsDirs, helperLayer = dirs, layer
	var err error
	out := captureFile(t, &os.Stdout, func() { err = runHelperList(helperListCmd, nil) })
	return out, err
}

// A layer asked for by name is listed as empty when its directory does not exist. Without --layer that directory is left out.
func TestHelperListShowsTheMissingDirectoryOfALayer(t *testing.T) {
	missing := filepath.Join(config.GetUserDataDir(), "helper-scripts")
	layer := string(config.ClassifyDataDir(missing))
	if out, err := helperListOutput(t, layer, missing); err != nil || !strings.Contains(out, missing) || !strings.Contains(out, "(no helpers)") {
		t.Errorf("with --layer: %q, %v", out, err)
	}
	if out, err := helperListOutput(t, "", missing); err != nil || strings.Contains(out, missing) {
		t.Errorf("without --layer: %q, %v", out, err)
	}
	if _, err := helperListOutput(t, "extra-root", missing); err == nil {
		t.Error("a layer with no directory is not refused")
	}
}

// A directory that cannot be read is never listed as empty.
func TestHelperListWarnsOfADirectoryItCannotRead(t *testing.T) {
	notDir := filepath.Join(t.TempDir(), "helper-scripts")
	if err := os.WriteFile(notDir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	warned := captureFile(t, &os.Stderr, func() {
		if out, err := helperListOutput(t, "", notDir); err != nil || strings.Contains(out, "o helpers") {
			t.Errorf("output %q, %v", out, err)
		}
	})
	if !strings.Contains(warned, notDir) {
		t.Errorf("warning %q does not name the directory", warned)
	}
}
