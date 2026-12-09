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
