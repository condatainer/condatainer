package build

import (
	"errors"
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
