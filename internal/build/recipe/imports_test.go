package recipe

import (
	"go/build"
	"slices"
	"strings"
	"testing"
)

// Every reader of a recipe imports this package, so it imports only what those readers already share.
func TestImportsOnlyLeafPackages(t *testing.T) {
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "github.com/condatainer/condatainer/internal/"
	allowed := []string{"artifact", "catalog/source/autoupdate", "module", "notation", "scheduler/jobrequest", "utils"}
	for _, imp := range pkg.Imports {
		if name, ok := strings.CutPrefix(imp, prefix); ok && !slices.Contains(allowed, name) {
			t.Errorf("recipe imports %s; it imports only %v", imp, allowed)
		}
	}
}
