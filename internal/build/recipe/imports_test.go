package recipe

import (
	"go/build"
	"slices"
	"strings"
	"testing"
)

// Every reader of a recipe imports this package, so it imports only what those readers already share.
func TestImportsOnlyArtifactNotationAndUtils(t *testing.T) {
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	const module = "github.com/condatainer/condatainer/internal/"
	allowed := []string{"artifact", "notation", "utils"}
	for _, imp := range pkg.Imports {
		if name, ok := strings.CutPrefix(imp, module); ok && !slices.Contains(allowed, name) {
			t.Errorf("recipe imports %s; it imports only %v", imp, allowed)
		}
	}
}
