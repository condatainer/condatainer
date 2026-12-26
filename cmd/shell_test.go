package cmd

import (
	"os"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/shell"
)

// A shell reads its rc file when it starts, so a change says where it takes effect.
func TestShellResultSaysWhereAChangeTakesEffect(t *testing.T) {
	for action, want := range map[shell.Action]bool{
		shell.Created: true, shell.Updated: true, shell.Removed: true, shell.Unchanged: false, shell.Absent: false,
	} {
		res := shell.Result{Changes: []shell.Change{{Path: "/home/me/.bashrc", Action: action}}}
		out := captureFile(t, &os.Stderr, func() { printShellResult(res) })
		if got := strings.Contains(out, "new shells"); got != want {
			t.Errorf("action %v: output = %q, want the note %v", action, out, want)
		}
	}
}
