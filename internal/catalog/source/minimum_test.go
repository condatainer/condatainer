package source

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/lifecycle"
	"github.com/condatainer/condatainer/internal/notation"
)

// laterHeader stands for the headers of a kind after a release that added #URL:.
type laterHeader struct {
	URL string `key:"#URL"`
}

var _ = notation.Declare[laterHeader](notation.Changes{
	{Name: "#URL", Record: lifecycle.Record{AddedIn: "1.2.0"}},
})

// withLaterURL makes #URL: of every kind an addition of 1.2.0 for one test.
func withLaterURL(t *testing.T) {
	t.Helper()
	old, client := headerOf, lifecycle.Client
	headerOf, lifecycle.Client = func(Kind) any { return laterHeader{} }, "9.9.9"
	t.Cleanup(func() { headerOf, lifecycle.Client = old, client })
}

func writeRecipe(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "recipes", "tool", "1.0")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

const body = "mkdir \"$CNT_BUILD_PREFIX\"\n"

func TestLintReportsAMissingOrLowMinimum(t *testing.T) {
	withLaterURL(t)
	for header, want := range map[string]string{
		"#URL: https://x\n":                     "#MIN_VERSION: is missing; write #MIN_VERSION: 1.2.0",
		"#MIN_VERSION: 1.1\n#URL: https://x\n":  "#MIN_VERSION: 1.1 is too low; write #MIN_VERSION: 1.2.0",
		"#MIN_VERSION: 1.2\n#URL: https://x\n":  "",
		"#MIN_VERSION: 9.0\n#URL: https://x\n":  "",
		"#DESC: baseline only\n":                "",
		"#MIN_VERSION: v1.2\n#URL: https://x\n": "is not a version",
	} {
		res, err := Lint([]string{writeRecipe(t, "#!/bin/bash\n"+header+body)}, "", LevelRetired)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, f := range res.Findings {
			got = append(got, f.String())
		}
		switch {
		case want == "" && len(got) != 0:
			t.Errorf("%q: findings = %q", header, got)
		case want != "" && (len(got) != 1 || !strings.Contains(got[0], want)):
			t.Errorf("%q: findings = %q, want one with %q", header, got, want)
		}
	}
}

// The line goes first in the block, keeps its note and the file's line endings, and a second run changes nothing.
func TestFixWritesTheMinimumFirst(t *testing.T) {
	withLaterURL(t)
	for before, after := range map[string]string{
		"#!/bin/bash\n#DESC: a\n#URL: https://x\n" + body:                 "#!/bin/bash\n#MIN_VERSION: 1.2.0\n#DESC: a\n#URL: https://x\n" + body,
		"#!/bin/bash\n#URL: https://x\n#MIN_VERSION: 1.0 ## why\n" + body: "#!/bin/bash\n#MIN_VERSION: 1.2.0  ## why\n#URL: https://x\n" + body,
		"#URL: https://x\r\necho \"$CNT_BUILD_PREFIX\"\r\n":               "#MIN_VERSION: 1.2.0\r\n#URL: https://x\r\necho \"$CNT_BUILD_PREFIX\"\r\n",
	} {
		path := writeRecipe(t, before)
		res, err := Fix([]string{path}, "", LevelRetired)
		if err != nil || len(res.Changed) != 1 || res.Errors() != 0 {
			t.Fatalf("%q: res = %+v, err = %v", before, res, err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != after {
			t.Errorf("got %q, want %q (%v)", got, after, err)
		}
		if res, err := Fix([]string{path}, "", LevelRetired); err != nil || len(res.Changed) != 0 {
			t.Errorf("a second fix changed %q (%v)", res.Changed, err)
		}
	}
}

// A source with a file that needs a minimum gets no index.
func TestIndexRefusesAMissingMinimum(t *testing.T) {
	withLaterURL(t)
	path := writeRecipe(t, "#!/bin/bash\n#URL: https://x\n"+body)
	root := filepath.Dir(filepath.Dir(filepath.Dir(path)))
	res, out, err := Index(root)
	if err != nil || res.Errors() != 1 || len(out.Changed) != 0 {
		t.Errorf("res = %+v, out = %+v, err = %v", res, out, err)
	}
}

// A helper's new header asks for no minimum. It is warned about until the file's minimum covers it.
func TestLintWarnsOfAHelperHeaderAnOlderClientSkips(t *testing.T) {
	withLaterURL(t)
	s := scanned{file: file{display: "helpers/svc", kind: KindHelper}, text: []byte("#!/bin/bash\n#URL: x\necho\n")}
	found := s.minimumFindings()
	if len(found) != 1 || found[0].Severity != SeverityWarning || found[0].String() != "helpers/svc:2: warning: #URL: is new in 1.2.0, and an older client skips it" {
		t.Errorf("findings = %v", found)
	}
	s.text = []byte("#!/bin/bash\n#MIN_VERSION: 1.2\n#URL: x\necho\n")
	if found := s.minimumFindings(); len(found) != 0 {
		t.Errorf("covered: findings = %v", found)
	}
}
