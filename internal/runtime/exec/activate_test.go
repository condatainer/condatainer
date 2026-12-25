package exec

import (
	"errors"
	"os/exec"
	"testing"
)

func TestWrapWithActivationRunsActivationThenExec(t *testing.T) {
	activation := "export CNT_TEST_ACTIVATED=1\n"
	command := []string{"bash", "-c", "echo activated=$CNT_TEST_ACTIVATED"}

	wrapped := wrapWithActivation(activation, command)
	out, err := exec.Command(wrapped[0], wrapped[1:]...).CombinedOutput()
	if err != nil {
		t.Fatalf("wrapped command: %v\n%s", err, out)
	}
	if got, want := string(out), "activated=1\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

// A command the container does not have is named, with the exit code a shell gives it.
func TestWrapWithActivationNamesMissingCommand(t *testing.T) {
	wrapped := wrapWithActivation("", []string{"cnt-no-such-command", "arg"})
	out, err := exec.Command(wrapped[0], wrapped[1:]...).CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 127 {
		t.Fatalf("err = %v, want exit code 127", err)
	}
	if got, want := string(out), "cnt-no-such-command: command not found in the container\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}
