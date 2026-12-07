package jobrequest

import (
	"go/build"
	"slices"
	"strings"
	"testing"
)

// A recipe may embed the parts, and catalog imports build/recipe, so this package imports no more than the header grammar needs.
func TestImportsOnlyTheHeaderGrammar(t *testing.T) {
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	allowed := []string{"internal/notation", "internal/utils/units", "internal/runtime/mount/subject"}
	for _, imp := range pkg.Imports {
		rest, ours := strings.CutPrefix(imp, "github.com/condatainer/condatainer/")
		if ours && !slices.Contains(allowed, rest) {
			t.Errorf("jobrequest imports %s; it imports only %v", imp, allowed)
		}
	}
}
