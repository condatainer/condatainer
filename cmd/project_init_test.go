package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/project/lock"
)

// Only `init` makes a project. Nothing is installed here, so it makes one with no root and says so.
//   - The folder is an argument, created when missing. --project names a project that exists, and is refused.
func TestProjectInit(t *testing.T) {
	root := newProject(t)
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0o775); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)

	if got, err := projectRoot(false); err != nil || got != root {
		t.Fatalf("projectRoot in a subfolder = (%q, %v), want the project above", got, err)
	}
	projectDir = sub
	if _, err := projectRoot(false); err == nil || !strings.Contains(err.Error(), "inside the project at") {
		t.Fatalf("--project on a subfolder = %v, want the project above named", err)
	}
	projectDir = ""
	cmd := newProjectInitCmd()
	cmd.SetContext(t.Context())
	_ = runProjectInit(cmd, nil)
	if got, err := projectRoot(false); err != nil || got != sub {
		t.Fatalf("after init, projectRoot = (%q, %v), want the nested project", got, err)
	}
	if err := runProjectInit(cmd, nil); err == nil || !strings.Contains(err.Error(), "already a project") {
		t.Errorf("a second init = %v, want refused", err)
	}
	made := filepath.Join(root, "made", "deeper")
	_ = runProjectInit(cmd, []string{made})
	if _, err := lock.RootAt(made); err != nil {
		t.Errorf("init of a missing folder made no project: %v", err)
	}
	if _, err := run(t, "project", "init", "--project", root); err == nil || !strings.Contains(err.Error(), "as an argument") {
		t.Errorf("init --project = %v, want refused", err)
	}
}

// A typed file is read from the current directory, and a path: key from the root.
func TestTypedRequestReadsAFileFromHere(t *testing.T) {
	root := newProject(t)
	for _, name := range []string{"ref.sqf", "step01/ref.sqf"} {
		writeScript(t, root, name, "")
	}
	t.Chdir(filepath.Join(root, "step01"))

	for typed, want := range map[string]string{
		"ref.sqf":       "path:step01/ref.sqf",
		"../ref.sqf":    "path:ref.sqf",
		"path:ref.sqf":  "path:ref.sqf",
		"samtools/1.24": "samtools/1.24",
	} {
		if got, err := typedRequest(root, lock.New(), typed); err != nil || got != want {
			t.Errorf("typedRequest(%q) = (%q, %v), want %q", typed, got, err, want)
		}
	}
}
