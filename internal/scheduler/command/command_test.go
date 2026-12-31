package command

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/scheduler/schedulertest"
	"github.com/condatainer/condatainer/internal/utils"
)

func TestWithOutputKeepsTheErrorWhenNothingWasPrinted(t *testing.T) {
	err := os.ErrNotExist
	if got := WithOutput(err, []byte(" \n")); got != err {
		t.Errorf("withOutput = %v, want the error itself", got)
	}
}

func setCommandTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := Timeout
	Timeout = d
	t.Cleanup(func() { Timeout = old })
}

// A site's wrapper script runs the real tool as a child, which keeps the output open after the wrapper is stopped.
func TestTimeoutEndsTheWaitForAWrappersChild(t *testing.T) {
	setCommandTimeout(t, 100*time.Millisecond)
	start := time.Now()
	_, err := Run(context.Background(), "SLURM", "submit", schedulertest.FakeTool(t, "sleep 20\necho done"))
	var timeout *model.TimeoutError
	if !errors.As(err, &timeout) {
		t.Errorf("error = %v, want a TimeoutError", err)
	}
	if took := time.Since(start); took > 15*time.Second {
		t.Errorf("returned after %s, want about the timeout", took)
	}
}

func TestCallerDeadlineIsNotTheConfiguredTimeout(t *testing.T) {
	for _, configured := range []time.Duration{0, time.Minute} {
		setCommandTimeout(t, configured)
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err := Run(ctx, "SLURM", "job-status", schedulertest.FakeTool(t, "exec sleep 20"))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("timeout %s: error = %v, want the caller's deadline", configured, err)
		}
	}
}

func TestCommandThatLeavesAChildKeepsItsOutput(t *testing.T) {
	out, err := Run(context.Background(), "SLURM", "submit", schedulertest.FakeTool(t, "sleep 20 &\necho 12"))
	if err != nil || strings.TrimSpace(string(out)) != "12" {
		t.Errorf("output = %q, %v; want 12", out, err)
	}
}

func TestCommandEnvRestoresRealHome(t *testing.T) {
	t.Setenv(utils.EnvRealHome, "")
	if env := Env(); env != nil {
		t.Errorf("commandEnv without a replaced HOME = %d entries, want nil", len(env))
	}

	t.Setenv("HOME", "/scratch/u/home")
	t.Setenv(utils.EnvRealHome, "/home/u")
	var homes []string
	for _, entry := range Env() {
		if strings.HasPrefix(entry, "HOME=") {
			homes = append(homes, entry)
		}
	}
	if len(homes) != 1 || homes[0] != "HOME=/home/u" {
		t.Errorf("HOME entries = %v, want exactly HOME=/home/u", homes)
	}
}

// A tool can print a line on stderr between two parts of its document.
func TestRunSplitKeepsTheDocumentWhole(t *testing.T) {
	out, said, err := RunSplit(context.Background(), nil, "TEST", "read", "sh", "-c", `printf '{"a":'; echo 'no such job' >&2; printf '1}'; exit 3`)
	if string(out) != `{"a":1}` || string(said) != "no such job\n" || !Exited(err) {
		t.Errorf("stdout %q, stderr %q, %v", out, said, err)
	}
}
