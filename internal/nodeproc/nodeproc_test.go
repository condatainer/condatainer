package nodeproc

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeDaemon starts a process that waits, with name in its command line, and returns its PID.
func fakeDaemon(t *testing.T, name string) (pid int, ended <-chan struct{}) {
	t.Helper()
	cmd := exec.Command("sh", "-c", "read x", name)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// A process that has just started shows an empty command line for a moment.
	for deadline := time.Now().Add(5 * time.Second); !(Proc{PID: cmd.Process.Pid, Command: name}).RunsHere(); {
		if time.Now().After(deadline) {
			t.Fatal("the process never showed its command line")
		}
		time.Sleep(time.Millisecond)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }() //nolint:errcheck
	t.Cleanup(func() { stdin.Close(); <-done })
	return cmd.Process.Pid, done
}

// fakeSSH puts an ssh on PATH that runs body, with the remote command as its last argument.
func fakeSSH(t *testing.T, body string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
}

func TestStopEndsTheProcessAndNoOther(t *testing.T) {
	for name, host := range map[string]string{"on this node": "127.0.0.1", "over ssh": "other-node.invalid"} {
		t.Run(name, func(t *testing.T) {
			fakeSSH(t, "for last; do :; done\nexec sh -c \"$last\"\n")
			pid, ended := fakeDaemon(t, "_some_daemon")
			p := Proc{Host: host, PID: pid, Command: "_some_daemon"}
			if running, err := p.Running(t.Context()); !running || err != nil {
				t.Errorf("Running = %v, %v, want true", running, err)
			}
			if err := p.Stop(t.Context()); err != nil {
				t.Fatal(err)
			}
			<-ended
			if err := p.Stop(t.Context()); !errors.Is(err, ErrNotRunning) {
				t.Errorf("a second stop = %v, want ErrNotRunning", err)
			}

			other, _ := fakeDaemon(t, "something-else")
			p.PID = other
			if err := p.Stop(t.Context()); !errors.Is(err, ErrNotRunning) {
				t.Errorf("stopping the PID of another program = %v, want ErrNotRunning", err)
			}
			if err := syscall.Kill(other, 0); err != nil {
				t.Errorf("another program was stopped: %v", err)
			}
		})
	}
}

// A node that cannot be reached leaves the state of its process unknown, not stopped.
func TestAnUnreachableNodeIsNotAStoppedProcess(t *testing.T) {
	fakeSSH(t, "echo 'connect to host x: Connection timed out' >&2\nexit 255\n")
	p := Proc{Host: "other-node.invalid", PID: 1, Command: "_some_daemon"}
	if _, err := p.Running(t.Context()); !errors.Is(err, ErrNodeUnreachable) {
		t.Errorf("Running = %v, want ErrNodeUnreachable", err)
	}
	if err := p.Stop(t.Context()); !errors.Is(err, ErrNodeUnreachable) || !strings.Contains(err.Error(), "Connection timed out") {
		t.Errorf("Stop = %v, want ErrNodeUnreachable with ssh's reason", err)
	}
}
