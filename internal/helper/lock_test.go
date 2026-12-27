package helper

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/image/producer"
)

func TestHeadlessLiveness(t *testing.T) {
	t.Setenv("CNT_HELPER_ID", "t-1")
	t.Setenv("CNT_HELPER_STATE_DIR", t.TempDir())

	if live, _ := HeadlessLiveness("t-1"); live != LivenessUnknown {
		t.Fatalf("no lock file: got %v, want unknown", live)
	}

	info := producer.Info{Runner: "local", Node: producer.Hostname(), PID: 4242}
	lock, err := HoldLock(LockFilePath("t-1"), info)
	if err != nil {
		t.Fatal(err)
	}
	live, got := HeadlessLiveness("t-1")
	if live != LivenessAlive || got.PID != 4242 {
		t.Fatalf("held: got %v %+v, want alive with the recorded owner", live, got)
	}

	lock.Close()
	if live, got = HeadlessLiveness("t-1"); live != LivenessGone || got.PID != 4242 {
		t.Fatalf("released: got %v %+v, want gone with the recorded owner", live, got)
	}
}

func TestKillHeadlessProcessRefusesOtherHost(t *testing.T) {
	t.Setenv("CNT_HELPER_ID", "t-2")
	t.Setenv("CNT_HELPER_STATE_DIR", t.TempDir())

	lock, err := HoldLock(LockFilePath("t-2"), producer.Info{Runner: "local", Node: "elsewhere", PID: 4242})
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := KillHeadlessProcess(&HelperRun{ID: "t-2"}); !errors.Is(err, ErrOtherHost) {
		t.Fatalf("got %v, want ErrOtherHost", err)
	}
}

// Only the wrapper of the run is signalled. A process that got its id later is left alone.
func TestKillHeadlessProcessSignalsOnlyTheWrapper(t *testing.T) {
	for id, script := range map[string]string{"t-3": wrapperName, "t-4": "other.sh"} {
		dir := filepath.Join(t.TempDir(), id)
		t.Setenv("CNT_HELPER_ID", id)
		t.Setenv("CNT_HELPER_STATE_DIR", dir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, script)
		if err := os.WriteFile(path, []byte("echo up\nsleep 60 & wait\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", path)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
		if _, err := out.Read(make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		lock, err := HoldLock(LockFilePath(id), producer.Info{Runner: "local", Node: producer.Hostname(), PID: cmd.Process.Pid})
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		if err := KillHeadlessProcess(&HelperRun{ID: id}); err != nil {
			t.Fatalf("%s: %v", script, err)
		}
		if script == wrapperName {
			_ = cmd.Wait()
			if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || ws.Signal() != syscall.SIGTERM {
				t.Errorf("the wrapper ended with %v, want SIGTERM", cmd.ProcessState)
			}
			continue
		}
		var ws syscall.WaitStatus
		if pid, err := syscall.Wait4(cmd.Process.Pid, &ws, syscall.WNOHANG, nil); pid != 0 || err != nil {
			t.Errorf("another process was signalled: %v, %v", ws, err)
		}
	}
}

// A wrapper whose lock is free and that recorded no end was killed, so its run failed.
func TestRunningHelpersClosesAKilledHeadlessRunAsFailed(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	const id = "igv-1"
	if !makeStateDir(id) {
		t.Fatal("no state dir")
	}
	if err := AppendHistory(&HelperRun{ID: id, Name: "igv", Runner: "local", Status: "running", StartedAt: time.Now(), WalltimeSecs: 3600}); err != nil {
		t.Fatal(err)
	}
	lock, err := HoldLock(LockFilePath(id), producer.Info{Runner: "local", Node: producer.Hostname(), PID: 4242})
	if err != nil {
		t.Fatal(err)
	}
	lock.Close()
	if runs, err := RunningHelpers("igv"); err != nil || len(runs) != 0 {
		t.Fatalf("running: %v, %v", runs, err)
	}
	if got := HistoryEntryForID(id).Status; got != "failed" {
		t.Errorf("status = %q, want failed", got)
	}
}
