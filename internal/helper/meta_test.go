package helper

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeHelper(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "demo")
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// A helper's description survives a header that does not read.
func TestScriptDescription(t *testing.T) {
	path := writeHelper(t, "#!/bin/bash\n#DESC: RStudio Server\n#MEM: lots\n")
	if got := ScriptDescription(path); got != "RStudio Server" {
		t.Errorf("description = %q", got)
	}
}

func TestPlanRunRefusesAnUnparsableHeader(t *testing.T) {
	path := writeHelper(t, "#MEM: lots\n")
	_, err := PlanRun(t.Context(), RunOptions{ScriptPath: path, ScriptName: "demo"})
	if err == nil || !strings.Contains(err.Error(), "helper demo") || !strings.Contains(err.Error(), "#MEM on line 1") {
		t.Fatalf("error = %v, want the helper and the bad line named", err)
	}
}
