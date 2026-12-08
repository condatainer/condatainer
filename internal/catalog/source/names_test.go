package source

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/lifecycle"
	"github.com/condatainer/condatainer/internal/notation"
)

// renamedHeader stands for the headers of a build recipe after #HOMEPAGE: was renamed to #URL:.
type renamedHeader struct {
	URL string `key:"#URL"`
}

var _ = notation.Declare[renamedHeader](notation.Changes{
	{Name: "#HOMEPAGE", New: "#URL", Record: lifecycle.Record{DeprecatedIn: "1.1.0", RetiredIn: "2.0.0"}},
})

func TestLevelSaysWhichOldNamesFailAndAreRenamed(t *testing.T) {
	old, client := headerOf, lifecycle.Client
	headerOf = func(Kind) any { return renamedHeader{} }
	t.Cleanup(func() { headerOf, lifecycle.Client = old, client })

	before := "#!/bin/bash\n#HOMEPAGE: https://x\n" + body
	for _, c := range []struct {
		client string
		level  Level
		fails  bool
	}{
		{"1.5.0", LevelRetired, false},
		{"1.5.0", LevelDeprecated, true},
		{"2.0.0", LevelRetired, true},
	} {
		lifecycle.Client = c.client
		path := writeRecipe(t, before)
		res, err := Lint([]string{path}, "", c.level)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(res.Findings, func(f Finding) bool { return f.Key == "#HOMEPAGE" && strings.Contains(f.Message, "#URL") })
		if i < 0 || (res.Findings[i].Severity == SeverityError) != c.fails {
			t.Errorf("%s %s: findings = %+v", c.client, c.level, res.Findings)
		}

		// The renamed header raises the minimum, which the same run writes.
		want := before
		if c.fails {
			want = "#!/bin/bash\n#MIN_VERSION: 1.1.0\n#URL: https://x\n" + body
		}
		if _, err := Fix([]string{path}, "", c.level); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Errorf("%s %s: got %q, want %q (%v)", c.client, c.level, got, want, err)
		}
	}
}

// What a reader warns of is a finding, so a check that found one does not say there is nothing.
func TestAReaderWarningIsAFinding(t *testing.T) {
	res, err := Lint([]string{writeRecipe(t, "#!/bin/bash\n"+body+"#DEP: late/1.0\n")}, "", LevelRetired)
	if err != nil || res.Errors() != 0 || len(res.Findings) != 1 {
		t.Fatalf("findings = %+v, err = %v", res.Findings, err)
	}
	if f := res.Findings[0]; f.Severity != SeverityWarning || f.Line != 3 {
		t.Errorf("finding = %+v", f)
	}
}
