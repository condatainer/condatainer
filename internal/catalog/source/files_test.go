package source

import (
	"os"
	"path/filepath"
	"testing"
)

// recipes/ may be a link, and a hidden folder is not part of the source.
func TestCollectFollowsALinkedRecipesFolder(t *testing.T) {
	real, root := t.TempDir(), t.TempDir()
	for _, name := range []string{"tool/1.0", "tool/.ipynb_checkpoints/1.0-checkpoint"} {
		p := filepath.Join(real, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(real, filepath.Join(root, "recipes")); err != nil {
		t.Fatal(err)
	}
	files, err := collect([]string{root}, "", nil)
	if err != nil || len(files) != 1 || files[0].name != "recipes/tool/1.0" || files[0].path != filepath.Join(root, "recipes/tool/1.0") {
		t.Errorf("files = %+v, %v; want recipes/tool/1.0 alone", files, err)
	}
}
