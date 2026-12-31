package command

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/logging"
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

func TestALongWaitNamesTheCommand(t *testing.T) {
	old := noticeAfter
	noticeAfter = 100 * time.Millisecond
	t.Cleanup(func() { noticeAfter = old })
	slow, fast := schedulertest.FakeTool(t, "sleep 1\necho 12"), schedulertest.FakeTool(t, "echo 12")
	limited, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	noticeOf := func(ctx context.Context, tool string) string {
		var said bytes.Buffer
		out, err := Run(logging.WithWriter(ctx, &said), "LSF", "submit", tool)
		if err != nil || strings.TrimSpace(string(out)) != "12" {
			t.Errorf("output = %q, %v; want 12 alone", out, err)
		}
		return said.String()
	}
	if got := noticeOf(context.Background(), slow); strings.Count(got, "\n") != 1 || !strings.Contains(got, filepath.Base(slow)) {
		t.Errorf("a long wait says %q, want one line with the command", got)
	}
	if got := noticeOf(limited, slow); got != "" {
		t.Errorf("a wait with a deadline says %q", got)
	}
	noticeAfter = time.Minute
	if got := noticeOf(context.Background(), fast); got != "" {
		t.Errorf("a short wait says %q", got)
	}
}

func TestCommandsThatWaitTogetherGiveOneMessage(t *testing.T) {
	old := noticeAfter
	noticeAfter = 500 * time.Millisecond
	t.Cleanup(func() { noticeAfter = old })
	path := filepath.Join(t.TempDir(), "stderr")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func(stderr *os.File) { os.Stderr = stderr }(os.Stderr)
	os.Stderr = file
	var all sync.WaitGroup
	for range 4 {
		tool := schedulertest.FakeTool(t, "sleep 1")
		all.Go(func() { Run(context.Background(), "LSF", "list", tool) }) //nolint:errcheck
	}
	all.Wait()
	file.Close()
	if got, _ := os.ReadFile(path); strings.Count(string(got), "Still waiting") != 1 {
		t.Errorf("stderr = %q, want one message", got)
	}
}
