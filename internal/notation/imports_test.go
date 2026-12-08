package notation

import (
	"go/build"
	"strings"
	"testing"
)

func TestImportsOnlyUtilsAndLifecycle(t *testing.T) {
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range pkg.Imports {
		if strings.HasPrefix(imp, "github.com/condatainer/condatainer/") && !strings.HasSuffix(imp, "/internal/utils") && !strings.HasSuffix(imp, "/internal/lifecycle") {
			t.Errorf("notation imports %s; it may import only utils and lifecycle", imp)
		}
	}
}
