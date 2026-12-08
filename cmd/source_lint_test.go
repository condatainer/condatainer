package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sourceTree writes a source with one recipe and sets the working directory to its root.
func sourceTree(t *testing.T, recipe string) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "recipes", "tool", "1.0")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(recipe), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	sourceLintKind, sourceLintLevel, sourceLintFix = "", "retired", false
}

const lintRecipe = "#!/bin/bash\n#DESC: A tool\n#TARGET: tool/1.0\nmkdir \"$CNT_BUILD_PREFIX\"\n"

// A clean source prints nothing on stdout and succeeds.
func TestSourceLintCleanSource(t *testing.T) {
	sourceTree(t, lintRecipe)
	out, err := run(t, "source", "lint", ".")
	if err != nil || out != "" {
		t.Errorf("out = %q, err = %v", out, err)
	}
}

// A problem prints as file:line: error: #KEY: problem, and the command fails.
func TestSourceLintFailsOnAProblem(t *testing.T) {
	sourceTree(t, strings.Replace(lintRecipe, "#TARGET", "#NOPE: x\n#TARGET", 1))
	out, err := run(t, "source", "lint", ".")
	if err == nil || !strings.Contains(err.Error(), "1 problem(s) in 1 file(s) checked") {
		t.Errorf("err = %v", err)
	}
	if !strings.HasPrefix(out, "recipes/tool/1.0:3: error: #NOPE:") {
		t.Errorf("out = %q", out)
	}
}

// A file outside recipes/ and helpers/ is refused without --kind, and read with it.
func TestSourceLintKindFlag(t *testing.T) {
	sourceTree(t, lintRecipe)
	if err := os.WriteFile("run.sh", []byte("#!/bin/bash\n#DESC: run\necho hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "source", "lint", "run.sh"); err == nil || !strings.Contains(err.Error(), "--kind") {
		t.Errorf("without --kind: err = %v", err)
	}
	if _, err := run(t, "source", "lint", "--kind", "run", "run.sh"); err != nil {
		t.Errorf("with --kind run: %v", err)
	}
	if _, err := run(t, "source", "lint", "--kind", "recipe", "run.sh"); err == nil {
		t.Error("an unknown kind was accepted")
	}
}

// A warning is printed and does not fail the command. An unknown --level does.
func TestSourceLintWarningsAndLevel(t *testing.T) {
	sourceTree(t, lintRecipe+"#DEP: late/1.0\n")
	out, err := run(t, "source", "lint", ".")
	if err != nil || !strings.HasPrefix(out, "recipes/tool/1.0:5: warning: #DEP:") {
		t.Errorf("out = %q, err = %v", out, err)
	}
	if _, err := run(t, "source", "lint", "--level", "all", "."); err == nil {
		t.Error("an unknown level was accepted")
	}
}

// --fix leaves a file that needs no change as it is.
func TestSourceLintFixLeavesACleanSourceAlone(t *testing.T) {
	sourceTree(t, lintRecipe)
	out, err := run(t, "source", "lint", "--fix", ".")
	if err != nil || out != "" {
		t.Errorf("out = %q, err = %v", out, err)
	}
	if text, err := os.ReadFile(filepath.Join("recipes", "tool", "1.0")); err != nil || string(text) != lintRecipe {
		t.Errorf("file = %q, err = %v", text, err)
	}
}
