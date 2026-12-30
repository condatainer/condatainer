package procgroup

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// stopped runs a script as run does, stops it once it wrote a PID to the file it gets as $1, and returns that PID and how long the stop took.
func stopped(t *testing.T, script string, run func(*exec.Cmd) error) (pid int, took time.Duration) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan error, 1)
	go func() { ended <- run(exec.CommandContext(ctx, "bash", "-c", script, "bash", file)) }()
	for deadline := time.Now().Add(10 * time.Second); pid == 0; time.Sleep(10 * time.Millisecond) {
		data, _ := os.ReadFile(file)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		if time.Now().After(deadline) {
			t.Fatal("the program did not start")
		}
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	start := time.Now()
	cancel()
	select {
	case err := <-ended:
		if err == nil {
			t.Error("a stopped command reports success")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the command was not stopped")
	}
	return pid, time.Since(start)
}

// The shell waits for its program before it acts on a stop, as the one of a build does.
const trapped = `trap 'exit 130' TERM; bash -c 'echo $$ > "$0"; exec sleep 300' "$1"; true`

func TestAStopEndsWhatTheCommandStarted(t *testing.T) {
	pid, took := stopped(t, trapped, func(cmd *exec.Cmd) error { return Run(cmd, 5*time.Second) })
	if syscall.Kill(pid, 0) == nil {
		t.Error("the program still runs")
	}
	if took > 3*time.Second {
		t.Errorf("the stop took %s", took)
	}
}

func TestAProgramThatIgnoresTheStopIsKilled(t *testing.T) {
	pid, _ := stopped(t, `(trap '' TERM; echo $BASHPID > "$1"; while :; do sleep 0.05; done) & wait`,
		func(cmd *exec.Cmd) error { return Run(cmd, 300*time.Millisecond) })
	if syscall.Kill(pid, 0) == nil {
		t.Error("the program still runs")
	}
}

// A typed interrupt goes to the terminal's group, so a build step stays in it.
func TestABuildStepLeavesTheGroupOnlyWithoutATerminal(t *testing.T) {
	old := HasTerminal
	t.Cleanup(func() { HasTerminal = old })
	for _, terminal := range []bool{true, false} {
		HasTerminal = func() bool { return terminal }
		var out strings.Builder
		cmd := exec.CommandContext(t.Context(), "sh", "-c", "ps -o pgid= -p $$")
		cmd.Stdout = &out
		if err := RunStep(cmd); err != nil {
			t.Fatal(err)
		}
		if same := strings.TrimSpace(out.String()) == strconv.Itoa(syscall.Getpgrp()); same != terminal {
			t.Errorf("terminal %v: in this process's group = %v", terminal, same)
		}
	}
}
