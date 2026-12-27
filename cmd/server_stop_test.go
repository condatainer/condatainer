package cmd

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/nodeproc"
)

// putServer writes the PID file of a server on host, and returns its path.
func putServer(t *testing.T, host string, pid int) string {
	t.Helper()
	path := filepath.Join(config.GetUserStateDir(), "server-"+host+".pid")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(config.ServerState{Host: host, Port: 4321, PID: pid})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// putSSH puts an ssh on PATH that runs body, with the remote command as its last argument.
func putSSH(t *testing.T, body string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
}

// waitingServer starts a process that looks like a server, and returns its PID and what closes when it ends.
func waitingServer(t *testing.T) (int, <-chan struct{}) {
	t.Helper()
	c := exec.Command("sh", "-c", "read x", "_server_daemon")
	stdin, err := c.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { c.Wait(); close(ended) }() //nolint:errcheck
	t.Cleanup(func() { stdin.Close(); <-ended })
	// A process that just started has no command line to read for a moment.
	for proc := (&config.ServerState{PID: c.Process.Pid}).Proc(); !proc.RunsHere(); {
		time.Sleep(time.Millisecond)
	}
	return c.Process.Pid, ended
}

func TestServerStopEndsTheServerOfThisNode(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	here, _ := os.Hostname()
	pid, ended := waitingServer(t)
	putServer(t, here, pid)
	out := captureFile(t, &os.Stderr, func() {
		if err := stopServer(t.Context(), ""); err != nil {
			t.Error(err)
		}
	})
	<-ended
	if !strings.Contains(out, "stopped") {
		t.Errorf("output = %q, want stopped", out)
	}
}

// The number of a server that is gone can belong to another program, which is left alone.
func TestServerStopLeavesAnotherProgramAlone(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	here, _ := os.Hostname()
	pidFile := putServer(t, here, os.Getpid())
	out := captureFile(t, &os.Stderr, func() {
		if err := stopServer(t.Context(), ""); err != nil {
			t.Error(err)
		}
	})
	if _, err := os.Stat(pidFile); !os.IsNotExist(err) || !strings.Contains(out, "had already ended") {
		t.Errorf("output = %q, PID file %v; want it ended and removed", out, err)
	}
}

func TestServerStopKeepsThePIDFileOfANodeItCannotReach(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	putSSH(t, "echo 'Connection timed out' >&2\nexit 255\n")
	pidFile := putServer(t, "login2.invalid", 1)
	err := stopServer(t.Context(), "login2")
	if !errors.Is(err, nodeproc.ErrNodeUnreachable) || !strings.Contains(err.Error(), pidFile) {
		t.Errorf("err = %v, want an unreachable node that names %s", err, pidFile)
	}
	if _, err := os.Stat(pidFile); err != nil {
		t.Errorf("the PID file is gone: %v", err)
	}
}

func TestFindServer(t *testing.T) {
	var nodes []serverNode
	for _, h := range []string{"login1.hpc", "login10.hpc", "login2.hpc"} {
		nodes = append(nodes, serverNode{ServerState: config.ServerState{Host: h}})
	}
	for _, tc := range []struct {
		pattern, want string
		err           error
	}{
		{"", "login2.hpc", nil},
		{"login1", "login1.hpc", nil},
		{"login10.hpc", "login10.hpc", nil},
		{"gin2", "login2.hpc", nil},
		{"login", "", errManyServersMatched},
		{"login3", "", errNoServerMatch},
	} {
		got, err := findServer(nodes, tc.pattern, "login2.hpc")
		if got.Host != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("findServer(%q) = %q, %v; want %q, %v", tc.pattern, got.Host, err, tc.want, tc.err)
		}
	}
}
