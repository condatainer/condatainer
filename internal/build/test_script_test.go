package build

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/meta"
)

// The tests run in order, see an app's bin/ and the #ENV: variables, and stop at the first failure with their own exit status.
func TestTestScriptRunsTheTestsInOrder(t *testing.T) {
	if testScript(nil, artifact.TypeApp, "/cnt/x", nil) != "" {
		t.Error("a recipe with no #TEST: added a script")
	}
	prefix := t.TempDir()
	if err := os.MkdirAll(filepath.Join(prefix, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prefix, "bin", "tool"), []byte("#!/bin/sh\necho tool 1.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := []meta.EnvVar{{Key: "TOOL_HOME", Value: "{prefix}/share"}}
	run := func(tests ...string) (string, error) {
		out, err := exec.Command("bash", "-c", testScript(tests, artifact.TypeApp, prefix, env)).CombinedOutput()
		return string(out), err
	}

	out, err := run(`tool | grep -q '1.0'`, `test "$TOOL_HOME" = "`+prefix+`/share"`)
	if err != nil {
		t.Fatalf("passing tests failed: %v\n%s", err, out)
	}

	out, err = run("tool | grep -q 2.0", "echo SECOND")
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != testFailedExit {
		t.Fatalf("err = %v, want exit %d\n%s", err, testFailedExit, out)
	}
	if !strings.Contains(out, "Test failed: tool | grep -q 2.0") || strings.Contains(out, "SECOND") {
		t.Errorf("output = %q, want the failed test named and the next one not run", out)
	}
}

// An app's tests see what its activate.d scripts export, with CONDA_PREFIX as a load sets it. A data build sources none.
func TestTestScriptSourcesActivateScripts(t *testing.T) {
	prefix := t.TempDir()
	dir := filepath.Join(prefix, "etc", "conda", "activate.d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "jdk.sh"), []byte("export CNT_TEST_JVM=\"$CONDA_PREFIX/lib/jvm\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for kind, test := range map[artifact.Type]string{
		artifact.TypeApp:  `test "$CNT_TEST_JVM" = "` + prefix + `/lib/jvm"`,
		artifact.TypeData: `test -z "${CNT_TEST_JVM:-}"`,
	} {
		if out, err := exec.Command("bash", "-c", testScript([]string{test}, kind, prefix, nil)).CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", kind, err, out)
		}
	}
}

// What an app's recipe appended lands in its activate.d, and a build that appended nothing adds no folder.
func TestActivateScript(t *testing.T) {
	if activateScript(artifact.TypeData, "/cnt/x", "x") != "" {
		t.Error("a data build moves an activate script")
	}
	prefix := t.TempDir()
	staged := filepath.Join(t.TempDir(), "staged.sh")
	script := strings.ReplaceAll(activateScript(artifact.TypeApp, prefix, "tool/1.0"), stagedActivateScript, staged)
	run := func() {
		t.Helper()
		if out, err := exec.Command("bash", "-c", script).CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}

	run()
	if entries, err := os.ReadDir(prefix); err != nil || len(entries) != 0 {
		t.Fatalf("a build with no activate script wrote %v, %v", entries, err)
	}
	if err := os.WriteFile(staged, []byte("export TOOL=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run()
	if got := readFile(t, filepath.Join(prefix, "etc", "conda", "activate.d", "tool--1.0.sh")); got != "export TOOL=1\n" {
		t.Errorf("activate script = %q", got)
	}
}

// A build script's exit status is kept, except one that would read as a stopped build or a failed test.
func TestTheBuildScriptsExitStatusIsKept(t *testing.T) {
	for code, want := range map[int]int{0: 0, 1: 1, 3: 3, 137: 137, 130: 1, testFailedExit: 1} {
		err := exec.Command("bash", "-c", fmt.Sprintf("bash -c 'exit %d' || %s", code, exitAsScript)).Run()
		got := 0
		if err != nil {
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatal(err)
			}
			got = exitErr.ExitCode()
		}
		if got != want {
			t.Errorf("a script that exits %d gives %d, want %d", code, got, want)
		}
	}
}
