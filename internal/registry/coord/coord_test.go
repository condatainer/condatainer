package coord

import (
	"go/build"
	"strings"
	"testing"
)

// catalog, registry and the project lock all import this package, so it imports none of them.
func TestImportsNothingOfThisProject(t *testing.T) {
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range pkg.Imports {
		if strings.HasPrefix(imp, "github.com/condatainer/condatainer/") {
			t.Errorf("coord imports %s", imp)
		}
	}
}
