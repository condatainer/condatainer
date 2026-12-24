package archive

import (
	"go/build"
	"slices"
	"strings"
	"testing"
)

// The build and the source commands both import this package, so it imports only what cannot lead back to them.
func TestImportsOnlyLeafPackages(t *testing.T) {
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "github.com/condatainer/condatainer/internal/"
	allowed := []string{"build/recipe", "utils"}
	for _, imp := range pkg.Imports {
		if name, ok := strings.CutPrefix(imp, prefix); ok && !slices.Contains(allowed, name) {
			t.Errorf("archive imports %s; it imports only %v", imp, allowed)
		}
	}
}
