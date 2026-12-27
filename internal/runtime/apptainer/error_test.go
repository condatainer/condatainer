package apptainer

import (
	"errors"
	"os/exec"
	"testing"
)

func TestExitCode(t *testing.T) {
	for script, want := range map[string]int{"exit 7": 7, "kill -KILL $$": 137, "kill -TERM $$": 143} {
		if got := (&ApptainerError{BaseErr: exec.Command("sh", "-c", script).Run()}).ExitCode(); got != want {
			t.Errorf("%s: exit code %d, want %d", script, got, want)
		}
	}
	if got := (&ApptainerError{BaseErr: errors.New("not started")}).ExitCode(); got != -1 {
		t.Errorf("a command that did not run: exit code %d, want -1", got)
	}
}
