package jobenv

import (
	"go/build"
	"strings"
	"testing"
)

// testenv clears the names held here, and scheduler's tests import testenv, so this package imports no other condatainer package.
func TestImportsNoOtherPackage(t *testing.T) {
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range pkg.Imports {
		if strings.HasPrefix(imp, "github.com/condatainer/condatainer/") {
			t.Errorf("jobenv imports %s; it imports no other condatainer package", imp)
		}
	}
}
