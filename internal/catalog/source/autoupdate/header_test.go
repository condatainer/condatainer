package autoupdate

import (
	"go/build"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/notation"
)

func TestUpdateHeaderReadsALine(t *testing.T) {
	var h UpdateHeader
	text := "#AUTOUPDATE: ph.version source=docker query=library/ubuntu regex=@version filter=22,24 min=22.04 update_default=true\n"
	if _, err := notation.DecodeHeader([]byte(text), &h); err != nil {
		t.Fatal(err)
	}
	if len(h.Updates) != 1 {
		t.Fatalf("updates = %+v", h.Updates)
	}
	u := h.Updates[0]
	if u.Target != "ph.version" || u.Source != "docker" || u.Query != "library/ubuntu" || u.Regex != "@version" ||
		!slices.Equal(u.Filter, []string{"22", "24"}) || u.Min != "22.04" || !u.UpdateDefault || u.Line != 1 {
		t.Errorf("update = %+v", u)
	}
}

// The readers of every kind of file embed the header, so the package stays a leaf.
func TestImportsOnlyNotation(t *testing.T) {
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range pkg.Imports {
		if strings.HasPrefix(imp, "github.com/condatainer/condatainer/") && !strings.HasSuffix(imp, "/internal/notation") {
			t.Errorf("autoupdate imports %s; it may import only notation", imp)
		}
	}
}

func TestDockerImage(t *testing.T) {
	for query, want := range map[string][2]string{
		"ubuntu":                   {"", "library/ubuntu"},
		"docker.io/ubuntu":         {"", "library/ubuntu"},
		"posit/r-base":             {"", "posit/r-base"},
		"ghcr.io/owner/image":      {"ghcr.io", "owner/image"},
		"localhost/image":          {"localhost", "image"},
		"127.0.0.1:5000/a/b":       {"127.0.0.1:5000", "a/b"},
		"docker.io/library/ubuntu": {"", "library/ubuntu"},
	} {
		registry, repository := DockerImage(query)
		if registry != want[0] || repository != want[1] {
			t.Errorf("%s = %q, %q, want %v", query, registry, repository, want)
		}
	}
}

func TestCompileRegex(t *testing.T) {
	rx, err := CompileRegex("@semver")
	if err != nil {
		t.Fatal(err)
	}
	if m := rx.FindStringSubmatch("v1.2.3"); m == nil || m[1] != "1.2.3" || rx.MatchString("v1.2.3-rc1") {
		t.Errorf("@semver = %v", rx)
	}
	for _, bad := range []string{"@newest", "(("} {
		if _, err := CompileRegex(bad); err == nil {
			t.Errorf("%s compiled", bad)
		}
	}
}
