package proxy

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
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

func TestStopEndsTheProxyAndOnlyAProxy(t *testing.T) {
	for name, host := range map[string]string{"on this node": "127.0.0.1", "over ssh": "other-node.invalid"} {
		t.Run(name, func(t *testing.T) {
			fakeSSH(t, "for last; do :; done\nexec sh -c \"$last\"\n")
			pid, ended := fakeDaemon(t, daemonCommand)
			ps := ProxyState{Host: host, PID: pid}
			if running, err := ps.Running(t.Context()); !running || err != nil {
				t.Errorf("Running = %v, %v, want true", running, err)
			}
			if err := ps.Stop(t.Context()); err != nil {
				t.Fatal(err)
			}
			<-ended
			if err := ps.Stop(t.Context()); !errors.Is(err, ErrNotRunning) {
				t.Errorf("a second stop = %v, want ErrNotRunning", err)
			}

			other, _ := fakeDaemon(t, "something-else")
			ps.PID = other
			if err := ps.Stop(t.Context()); !errors.Is(err, ErrNotRunning) {
				t.Errorf("stopping the PID of another program = %v, want ErrNotRunning", err)
			}
			if err := syscall.Kill(other, 0); err != nil {
				t.Errorf("another program was stopped: %v", err)
			}
		})
	}
}

// A node that cannot be reached leaves the state of its proxy unknown, not stopped.
func TestAnUnreachableNodeIsNotAStoppedProxy(t *testing.T) {
	fakeSSH(t, "echo 'connect to host x: Connection timed out' >&2\nexit 255\n")
	ps := ProxyState{Host: "other-node.invalid", PID: 1}
	if _, err := ps.Running(t.Context()); !errors.Is(err, ErrNodeUnreachable) {
		t.Errorf("Running = %v, want ErrNodeUnreachable", err)
	}
	if err := ps.Stop(t.Context()); !errors.Is(err, ErrNodeUnreachable) || !strings.Contains(err.Error(), "Connection timed out") {
		t.Errorf("Stop = %v, want ErrNodeUnreachable with ssh's reason", err)
	}
}

func TestADaemonLeavesThePIDFileOfANewerOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy.pid")
	for _, tc := range []struct {
		ps   ProxyState
		gone bool
	}{
		{ProxyState{Host: "login1", PID: os.Getpid() + 1}, false},
		{ProxyState{Host: "login2", PID: os.Getpid()}, false},
		{ProxyState{Host: "login1", PID: os.Getpid()}, true},
	} {
		if err := WritePidFileAt(path, tc.ps); err != nil {
			t.Fatal(err)
		}
		removeOwnPidFile(path, "login1")
		if _, err := os.Stat(path); os.IsNotExist(err) != tc.gone {
			t.Errorf("%+v: removed = %v, want %v", tc.ps, os.IsNotExist(err), tc.gone)
		}
	}
}

// A start whose port is taken says so to its parent, and leaves no PID file.
func TestDaemonReportsAPortInUse(t *testing.T) {
	isolate(t)
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := RunDaemon("login1", ln.Addr().(*net.TCPAddr).Port, false, 0, ""); !errors.Is(err, ErrPortTaken) {
		t.Errorf("err = %v, want ErrPortTaken", err)
	}
	if _, err := ReadPidFile(); !os.IsNotExist(err) {
		t.Errorf("a PID file was written: %v", err)
	}
	if line, _ := LastLogEvent(); !strings.Contains(line, "start failed: the port is in use") {
		t.Errorf("log = %q, want the failed start", line)
	}
}
