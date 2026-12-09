package cmd

import (
	"os"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/catalog/source"
)

func resetSourceUpdate() {
	sourceUpdateKind, sourceUpdateCheck, sourceUpdateDryRun, sourceUpdateStrict = "", false, false, false
	sourceUpdateMaxNew = source.DefaultMaxNew
	for _, name := range []string{"check", "dry-run", "strict", "max-new"} {
		sourceUpdateCmd.Flags().Lookup(name).Changed = false
	}
}

// --check passes a good line without writing, and fails on a bad one, which it prints.
func TestSourceUpdateCheck(t *testing.T) {
	const good = "#!/bin/bash\n#TARGET: tool/{{v}}\n#PH: v sort=down values=1.0\n#AUTOUPDATE: ph.v source=npm query=tool\nmkdir \"$CNT_BUILD_PREFIX\"\n"
	sourceTree(t, good)
	resetSourceUpdate()
	out, err := run(t, "source", "update", "--check", ".")
	if err != nil || out != "" {
		t.Errorf("out = %q, err = %v", out, err)
	}
	if data, _ := os.ReadFile("recipes/tool/1.0"); string(data) != good {
		t.Error("--check wrote the file")
	}

	if err := os.WriteFile("recipes/tool/1.0", []byte(strings.Replace(good, "ph.v ", "v ", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	resetSourceUpdate()
	out, err = run(t, "source", "update", "--check", ".")
	if err == nil || !strings.Contains(err.Error(), "1 problem(s)") || !strings.HasPrefix(out, "recipes/tool/1.0:4: error: #AUTOUPDATE: ") {
		t.Errorf("out = %q, err = %v", out, err)
	}

	resetSourceUpdate()
	if _, err := run(t, "source", "update", "--check", "--dry-run", "."); err == nil {
		t.Error("--check took --dry-run")
	}
	resetSourceUpdate()
	if _, err := run(t, "source", "update", "--max-new", "0", "."); err == nil || !strings.Contains(err.Error(), "1 or more") {
		t.Errorf("--max-new 0: err = %v", err)
	}
}

// A run writes what it reports. --dry-run writes nothing, --strict fails on a lost version, and a run where every line failed fails.
// source=dep keeps the test off the network.
func TestSourceUpdate(t *testing.T) {
	const wanted = "#!/bin/bash\n#TYPE: data\n#TARGET: want/{{v}}\n#PH: v sort=down values=9.0,1.0\n#DEP: tool/{{v}}\n#AUTOUPDATE: ph.v source=dep\nmkdir \"$CNT_BUILD_PREFIX\"\n"
	sourceTree(t, "#!/bin/bash\n#TARGET: tool/1.0\nmkdir \"$CNT_BUILD_PREFIX\"\n")
	write := func() {
		t.Helper()
		if err := os.WriteFile("recipes/want-template", []byte(wanted), 0o644); err != nil {
			t.Fatal(err)
		}
		resetSourceUpdate()
	}
	changed := func() bool {
		data, _ := os.ReadFile("recipes/want-template")
		return string(data) != wanted
	}
	t.Setenv("GITHUB_ACTIONS", "true")

	write()
	out, err := run(t, "source", "update", "--dry-run", ".")
	if err != nil || changed() || !strings.Contains(out, "recipes/want-template:6: #AUTOUPDATE: ph.v: removed 9.0\n") ||
		!strings.Contains(out, "::warning file=recipes/want-template,line=6::ph.v: 9.0 is gone from the source") {
		t.Errorf("--dry-run: err = %v, changed %v, out:\n%s", err, changed(), out)
	}
	write()
	if _, err := run(t, "source", "update", "."); err != nil || !changed() {
		t.Errorf("update: err = %v, changed %v", err, changed())
	}
	write()
	if _, err := run(t, "source", "update", "--strict", "."); err == nil || !strings.Contains(err.Error(), "1 listed version(s) are gone") || !changed() {
		t.Errorf("--strict: err = %v, changed %v", err, changed())
	}

	write()
	if err := os.Remove("recipes/tool/1.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "source", "update", "."); err == nil || !strings.Contains(err.Error(), "every update line failed") || changed() {
		t.Errorf("all failed: err = %v, changed %v", err, changed())
	}
}
