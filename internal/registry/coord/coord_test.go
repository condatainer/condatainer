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

func TestNormalizeRepository(t *testing.T) {
	for in, want := range map[string]string{
		"oci://ghcr.io/lab/cnt/":   "ghcr.io/lab/cnt",
		"localhost:5000/lab/cnt":   "localhost:5000/lab/cnt",
		"docker.io/lab/cnt":        "docker.io/lab/cnt",
		"docker.io/lab/a/b":        "",
		"ghcr.io":                  "",
		"ghcr.io/lab/cnt:tag":      "",
		"ghcr.io/lab/cnt@sha256:a": "",
	} {
		if got, err := NormalizeRepository(in); got != want || (err != nil) != (want == "") {
			t.Errorf("NormalizeRepository(%q) = (%q, %v), want %q", in, got, err, want)
		}
	}
}
