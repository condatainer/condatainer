package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/project/lock"
)

// A line is anchored at the project root, wherever the command is typed.
func TestProjectIgnoreAnchorsPathsAtTheRoot(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "src/tmp/a.py", "")
	writeScript(t, root, "data/b.sh", "")
	t.Chdir(filepath.Join(root, "src"))

	if _, err := run(t, "project", "ignore", "tmp/*.py", "../data", "/notebooks/"); err != nil {
		t.Fatal(err)
	}
	if got, want := ignoreList(t, root), "/data\n/notebooks/\n/src/tmp/*.py\n"; got != want {
		t.Errorf("list = %q, want %q", got, want)
	}
}

// The list has a row for each rule that leaves something out, of .gitignore and of project ignore.
func TestProjectIgnoreList(t *testing.T) {
	root := newProject(t)
	if out, err := runConsole(t, "project", "ignore", "--list"); err != nil || !strings.Contains(out, "Nothing is left out.") {
		t.Errorf("err = %v, empty list:\n%s", err, out)
	}
	for _, file := range []string{"data/a.sh", "old/b.sh", "runs/1/tmp/x.sh", "runs/2/tmp/x.sh", "src/tmp/c.sh", "src/tmp/d.sh", "z/e.sh"} {
		writeScript(t, root, file, "run\n")
	}
	writeScript(t, root, ".gitignore", "data/\n/runs/*/tmp/\n")
	if _, err := run(t, "project", "ignore", "old/", "src/tmp/*.sh", "z/*.sh", "gone/"); err != nil {
		t.Fatal(err)
	}
	out, err := run(t, "project", "ignore", "--list")
	want := "IGNORED       MATCHES  BY\n" +
		"data/         1        .gitignore\n" +
		"old/          1        project ignore\n" +
		"runs/*/tmp/   2        .gitignore\n" +
		"src/tmp/*.sh  2        project ignore\n" +
		"z/*.sh        1        project ignore\n" +
		"gone/         0        project ignore\n"
	if err != nil || out != want {
		t.Errorf("err = %v, got:\n%s\nwant:\n%s", err, out, want)
	}
}

func TestProjectIgnoreRemovesALine(t *testing.T) {
	root := newProject(t)
	if _, err := run(t, "project", "ignore", "a", "b"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "project", "ignore", "--remove", "a"); err != nil {
		t.Fatal(err)
	}
	if got := ignoreList(t, root); got != "/b\n" {
		t.Errorf("list = %q", got)
	}
	if _, err := run(t, "project", "ignore", "--remove", "a"); err == nil {
		t.Error("removing a line that is not there succeeded")
	}
	if _, err := run(t, "project", "ignore", "--remove", "b"); err != nil {
		t.Fatal(err)
	}
	if got := ignoreList(t, root); got != "" {
		t.Errorf("an empty list leaves a file: %q", got)
	}
}

func TestProjectIgnoreSkipsWhatGitignoreCovers(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, ".gitignore", "venv/\n")
	if _, err := run(t, "project", "ignore", "venv/lib", "other"); err != nil {
		t.Fatal(err)
	}
	if got := ignoreList(t, root); got != "/other\n" {
		t.Errorf("list = %q", got)
	}
}

func TestProjectIgnoreRefusesAPathOutsideTheProject(t *testing.T) {
	newProject(t)
	_, err := run(t, "project", "ignore", "../elsewhere")
	if err == nil || !strings.Contains(err.Error(), "outside the project") {
		t.Errorf("err = %v", err)
	}
}

func ignoreList(t *testing.T, root string) string {
	t.Helper()
	text, err := os.ReadFile(lock.IgnorePath(root))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(text)
}

// The scripts a line leaves out are named, so one that is too wide is seen.
func TestProjectIgnoreNamesTheScripts(t *testing.T) {
	root := newProject(t)
	if err := os.Mkdir(filepath.Join(root, "old"), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 7 {
		writeScript(t, root, fmt.Sprintf("old/%d.sh", i), "run\n")
	}
	out, err := runConsole(t, "project", "ignore", "/old/")
	if err != nil {
		t.Fatal(err)
	}
	for want, shown := range map[string]bool{"7 scripts left out": true, "  old/4.sh": true, "old/5.sh": false, "  and 2 more": true} {
		if strings.Contains(out, want) != shown {
			t.Errorf("%q shown = %v, want %v:\n%s", want, !shown, shown, out)
		}
	}
}
