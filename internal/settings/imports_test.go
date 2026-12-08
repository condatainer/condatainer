package settings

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
		if strings.HasPrefix(imp, "github.com/condatainer/condatainer/") && !strings.HasSuffix(imp, "/internal/utils") && !strings.Contains(imp, "/internal/utils/") && !strings.HasSuffix(imp, "/internal/lifecycle") {
			t.Errorf("settings imports %s; it may import only utils, its subpackages and lifecycle", imp)
		}
	}
}
