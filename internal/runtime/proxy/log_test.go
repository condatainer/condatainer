package proxy

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// isolate points the proxy's state, data and tmp directories at scratch ones.
func isolate(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("CNT_TMPDIR", t.TempDir())
}

// fakeTunnel is a tunnel that ends when the test says. end gives a reason, or nil, and closes Done.
func fakeTunnel() (t *Tunnel, end func(error)) {
	done := make(chan struct{})
	why := &cause{}
	t = &Tunnel{Stop: func() {}, Done: done, Method: "fake", why: why}
	return t, func(err error) {
		why.set(err)
		close(done)
	}
}

// runDaemon runs a daemon on a tunnel, and returns once its PID file is there.
func runDaemon(t *testing.T, tunnel *Tunnel, local bool) (port int, result <-chan error) {
	t.Helper()
	old := establishTunnel
	establishTunnel = func(string, string, string) (*Tunnel, error) { return tunnel, nil }
	t.Cleanup(func() { establishTunnel = old })
	port, err := FreePort()
	if err != nil {
		t.Fatal(err)
	}
	res := make(chan error, 1)
	go func() { res <- RunDaemon("login1", port, local, 0) }()
	read := ReadPidFile
	if local {
		read = ReadLocalPidFile
	}
	for range 100 {
		if _, err := read(); err == nil {
			return port, res
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the daemon did not start")
	return 0, nil
}

func waitFor(t *testing.T, result <-chan error) {
	t.Helper()
	select {
	case err := <-result:
		if err != nil {
			t.Errorf("RunDaemon = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the daemon did not end")
	}
}

func TestSharedDaemonLogsItsStartAndAStopBySignal(t *testing.T) {
	isolate(t)
	tunnel, _ := fakeTunnel()
	_, result := runDaemon(t, tunnel, false)
	syscall.Kill(os.Getpid(), syscall.SIGTERM) //nolint:errcheck — the daemon has taken the signal
	waitFor(t, result)
	data, _ := os.ReadFile(LogPath())
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], " started on port ") || !strings.HasSuffix(lines[1], " stopped: signal terminated") {
		t.Errorf("log = %q, want a start and a stop by signal", lines)
	}
}

func TestSharedDaemonLogsWhyItsTunnelEnded(t *testing.T) {
	isolate(t)
	tunnel, end := fakeTunnel()
	_, result := runDaemon(t, tunnel, false)
	end(errors.New("keepalive failed: broken pipe"))
	waitFor(t, result)
	line, ended := LastLogEvent()
	if !strings.HasSuffix(line, " stopped: tunnel closed: keepalive failed: broken pipe") || !ended {
		t.Errorf("last event = %q, ended %v; want the tunnel's reason", line, ended)
	}
}

func TestSharedDaemonLogsAStartThatFailed(t *testing.T) {
	isolate(t)
	old := establishTunnel
	establishTunnel = func(string, string, string) (*Tunnel, error) { return nil, errors.New("all tunnel methods failed") }
	t.Cleanup(func() { establishTunnel = old })
	port, err := FreePort()
	if err != nil {
		t.Fatal(err)
	}
	if err := RunDaemon("login1", port, false, 0); err == nil {
		t.Fatal("RunDaemon succeeded with no tunnel")
	}
	line, ended := LastLogEvent()
	if !strings.Contains(line, " start failed: no working tunnel to login1: all tunnel methods failed") || !ended {
		t.Errorf("last event = %q, ended %v; want the failed start", line, ended)
	}
}

func TestLogKeepsTheLastLines(t *testing.T) {
	isolate(t)
	for i := range logKeep + 10 {
		if err := appendLog(LogPath(), fmt.Sprintf("event %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := os.ReadFile(LogPath())
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != logKeep || !strings.HasSuffix(lines[len(lines)-1], fmt.Sprintf("event %d", logKeep+9)) {
		t.Errorf("%d lines, last %q; want %d, ending at the newest", len(lines), lines[len(lines)-1], logKeep)
	}
}

func TestLastLogEventTellsAStartFromAnEnd(t *testing.T) {
	isolate(t)
	if line, _ := LastLogEvent(); line != "" {
		t.Errorf("last event of no log = %q", line)
	}
	appendLog(LogPath(), "started on port 1 via login1") //nolint:errcheck
	if _, ended := LastLogEvent(); ended {
		t.Error("a start is reported as an end")
	}
	appendLog(LogPath(), "stopped: signal killed") //nolint:errcheck
	if _, ended := LastLogEvent(); !ended {
		t.Error("a stop is not reported as an end")
	}
}

// A per-job proxy prints its end, and writes no log.
func TestPerJobDaemonPrintsItsEndAndWritesNoLog(t *testing.T) {
	isolate(t)
	r, w, _ := os.Pipe()
	old := os.Stderr
	os.Stderr = w
	t.Cleanup(func() { os.Stderr = old })
	tunnel, end := fakeTunnel()
	_, result := runDaemon(t, tunnel, true)
	end(errors.New("keepalive got no reply in 30s"))
	waitFor(t, result)
	w.Close()
	os.Stderr = old
	out, _ := io.ReadAll(r)
	if !strings.Contains(string(out), "Proxy stopped at ") || !strings.Contains(string(out), "tunnel closed: keepalive got no reply in 30s") {
		t.Errorf("stderr = %q, want the end with its reason", out)
	}
	if _, err := os.Stat(LogPath()); !os.IsNotExist(err) {
		t.Errorf("a per-job proxy wrote %s", LogPath())
	}
}
