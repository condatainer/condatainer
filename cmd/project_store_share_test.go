package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/store"
)

// A build of the project is copied into the store of the layer once, and the project keeps its own.
func TestProjectStoreShare(t *testing.T) {
	root, layer := t.TempDir(), t.TempDir()
	kept := keepBuild(t, root, "kept")
	_, short, _ := strings.Cut(strings.TrimSuffix(filepath.Base(kept), ".sqf"), "@")

	for _, want := range []bool{true, false} {
		candidate, added, err := shareKeptBuild(root, "env@"+short, layer, []string{layer})
		if err != nil {
			t.Fatal(err)
		}
		if added != want || filepath.Dir(candidate.Path) != filepath.Join(layer, store.DirName) {
			t.Errorf("added = %t, want %t; path %s", added, want, candidate.Path)
		}
	}
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("the project lost its copy: %v", err)
	}
	if _, _, err := shareKeptBuild(root, "env@000000000000", layer, []string{layer}); err == nil {
		t.Error("a build the project does not have was accepted")
	}
}
