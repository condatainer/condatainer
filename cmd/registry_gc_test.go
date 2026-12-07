package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/lifecycle"
	"github.com/condatainer/condatainer/internal/testenv"
)

// A recipe for a newer client is still a recipe, so --no-recipe keeps its builds.
func TestRecipeCheckKeepsANewerRecipe(t *testing.T) {
	old := lifecycle.Client
	lifecycle.Client = "1.0.0"
	t.Cleanup(func() { lifecycle.Client = old })

	root := t.TempDir()
	path := filepath.Join(root, "recipes", "tool", "1.0")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(testenv.Recipe("tool/1.0", "#MIN_VERSION: 99.0\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Open(t.Context(), []catalog.Spec{{Name: "test", Base: root}}, catalog.Cache{})
	if err != nil {
		t.Fatal(err)
	}
	has, err := recipeCheck(registryEndpoint{ctx: t.Context(), source: cat[0]})
	if err != nil {
		t.Fatal(err)
	}
	if !has("tool/1.0") || has("gone/1.0") {
		t.Errorf("has(tool/1.0) = %v, has(gone/1.0) = %v", has("tool/1.0"), has("gone/1.0"))
	}
}
