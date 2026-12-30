package cmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stopScript runs a script, stops it once the file "started" exists in dir, and returns what supervise does.
func stopScript(t *testing.T, dir, script string, grace time.Duration) error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan error, 1)
	go func() { ended <- supervise(ctx, []string{"bash", "-c", script, "bash", dir}, grace) }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the script did not start its app")
		}
	}
	cancel()
	select {
	case err := <-ended:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("the script was not stopped")
		return nil
	}
}

// The shell ends at once on a stop. Its app still gets the signal and the time to save.
func TestSuperviseStopReachesTheApp(t *testing.T) {
	dir := t.TempDir()
	err := stopScript(t, dir, `(trap 'sleep 0.3; : > "$1/saved"; exit' TERM; : > "$1/started"; while :; do sleep 0.05; done) & wait $!`, 5*time.Second)
	if err != appExitError(143) {
		t.Errorf("err = %v, want the shell's code 143", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "saved")); err != nil {
		t.Error("the app was not waited for")
	}
}

func TestSuperviseKillsAnAppThatIgnoresTheStop(t *testing.T) {
	start := time.Now()
	_ = stopScript(t, t.TempDir(), `(trap '' TERM; : > "$1/started"; while :; do sleep 0.05; done) & wait $!`, 300*time.Millisecond)
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %s", took)
	}
}

func TestSuperviseReturnsTheExitCode(t *testing.T) {
	for script, want := range map[string]error{"exit 0": nil, "exit 7": appExitError(7)} {
		if err := supervise(context.Background(), []string{"bash", "-c", script}, time.Second); err != want {
			t.Errorf("%s: err = %v, want %v", script, err, want)
		}
	}
}

// The script waits for an orphan to leave the process table, which it does once its new parent collected it.
func TestSuperviseCollectsAnOrphanAndKeepsTheExitCode(t *testing.T) {
	script := `(sleep 0.2 & echo $! > "$1"); pid=$(cat "$1"); for i in {1..100}; do [ -e "/proc/$pid" ] || exit 7; sleep 0.05; done; exit 1`
	err := supervise(context.Background(), []string{"bash", "-c", script, "bash", filepath.Join(t.TempDir(), "pid")}, time.Second)
	if err != appExitError(7) {
		t.Errorf("err = %v, want 7: 1 is an orphan left as a zombie", err)
	}
}

// A shell exits with 127 for a command that it does not find, and scripts test for it.
func TestSuperviseNamesAMissingCommand(t *testing.T) {
	out, err := captureStderr(t, "_supervise", "cnt-no-such-command")
	if err != appExitError(127) || !strings.Contains(out, "cnt-no-such-command: command not found") {
		t.Errorf("err = %v, stderr %q", err, out)
	}
}
