package cmd

import (
	"os"
	"strings"
	"testing"
)

// A clean source gets its index files, and a second run says it is current.
func TestSourceIndexWritesAndThenIsCurrent(t *testing.T) {
	sourceTree(t, lintRecipe)
	if out, err := run(t, "source", "index", "."); err != nil || out != "" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
	for _, name := range []string{"recipes.json", "recipes.json.gz", "helpers.json", "helpers.json.gz"} {
		if _, err := os.Stat("index/" + name); err != nil {
			t.Errorf("index/%s: %v", name, err)
		}
	}
	if _, err := run(t, "source", "index", "."); err != nil {
		t.Errorf("second run: %v", err)
	}
}

// A problem prints as lint prints it, fails the command and writes nothing.
func TestSourceIndexRefusesAProblem(t *testing.T) {
	sourceTree(t, strings.Replace(lintRecipe, "#TARGET", "#NOPE: x\n#TARGET", 1))
	out, err := run(t, "source", "index", ".")
	if err == nil || !strings.Contains(err.Error(), "no index written") {
		t.Errorf("err = %v", err)
	}
	if !strings.HasPrefix(out, "recipes/tool/1.0:3: error: #NOPE:") {
		t.Errorf("out = %q", out)
	}
	if _, err := os.Stat("index"); err == nil {
		t.Error("index/ was written")
	}
}
