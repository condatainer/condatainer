package proxy

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// quickReconnect makes the waits between tries short.
func quickReconnect(t *testing.T) {
	t.Helper()
	first, longest := reconnectFirst, reconnectMax
	reconnectFirst, reconnectMax = 10*time.Millisecond, 40*time.Millisecond
	t.Cleanup(func() { reconnectFirst, reconnectMax = first, longest })
}

// eventually waits for ok to hold.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 250 {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("never happened: %s", what)
}

// loseAndRegain runs a daemon whose tunnel is lost, fails to reopen once, and comes back. Then it stops the daemon.
func loseAndRegain(t *testing.T, local bool) {
	t.Helper()
	quickReconnect(t)
	read := ReadPidFile
	if local {
		read = ReadLocalPidFile
	}
	first, end := fakeTunnel()
	second, _ := fakeTunnel()
	allow := make(chan struct{})
	_, result := runDaemon(t, first, local)
	before, err := read()
	if err != nil {
		t.Fatal(err)
	}
	failed := false
	establishTunnel = func(string, string, string) (*Tunnel, error) {
		if !failed {
			failed = true
			return nil, errors.New("connection refused")
		}
		<-allow
		return second, nil
	}
	end(errors.New("keepalive got no reply in 30s"))
	eventually(t, "the PID file says the connection is lost", func() bool {
		ps, err := read()
		return err == nil && ps.LostSince != ""
	})
	close(allow)
	eventually(t, "the PID file says the connection is back", func() bool {
		ps, err := read()
		return err == nil && *ps == *before
	})
	syscall.Kill(os.Getpid(), syscall.SIGTERM) //nolint:errcheck — the daemon has taken the signal
	waitFor(t, result)
	if _, err := read(); !os.IsNotExist(err) {
		t.Errorf("PID file after the stop: %v, want none", err)
	}
}

func TestSharedDaemonReconnectsAndLogsIt(t *testing.T) {
	isolate(t)
	loseAndRegain(t, false)
	data, _ := os.ReadFile(LogPath())
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	want := []string{" started on port ", " lost its connection to login1 and is reconnecting: keepalive got no reply in 30s", " reconnected to login1", " stopped: signal terminated"}
	if len(lines) != len(want) {
		t.Fatalf("log = %q, want %d lines", lines, len(want))
	}
	for i, w := range want {
		if !strings.Contains(lines[i], w) {
			t.Errorf("log line %d = %q, want %q in it", i, lines[i], w)
		}
	}
}

func TestPerJobDaemonPrintsItsEventsAndWritesNoLog(t *testing.T) {
	isolate(t)
	r, w, _ := os.Pipe()
	old := os.Stderr
	os.Stderr = w
	t.Cleanup(func() { os.Stderr = old })
	loseAndRegain(t, true)
	w.Close()
	os.Stderr = old
	out, _ := io.ReadAll(r)
	for _, want := range []string{"Proxy lost its connection to login1 at ", "keepalive got no reply in 30s", "Proxy reconnected to login1 at ", "Proxy stopped at "} {
		if !strings.Contains(string(out), want) {
			t.Errorf("stderr = %q, want %q in it", out, want)
		}
	}
	if _, err := os.Stat(LogPath()); !os.IsNotExist(err) {
		t.Errorf("a per-job proxy wrote %s", LogPath())
	}
}

func TestADaemonStopsWhileItReconnects(t *testing.T) {
	isolate(t)
	quickReconnect(t)
	reconnectFirst, reconnectMax = time.Minute, time.Minute
	tunnel, end := fakeTunnel()
	_, result := runDaemon(t, tunnel, false)
	end(errors.New("gone"))
	eventually(t, "the connection is lost", func() bool {
		ps, err := ReadPidFile()
		return err == nil && ps.LostSince != ""
	})
	syscall.Kill(os.Getpid(), syscall.SIGTERM) //nolint:errcheck
	waitFor(t, result)
}

func TestADaemonEndsWhenNoTryIsLeft(t *testing.T) {
	isolate(t)
	quickReconnect(t)
	tunnel, end := fakeTunnel()
	_, result := runDaemon(t, tunnel, false)
	var tries atomic.Int32
	establishTunnel = func(string, string, string) (*Tunnel, error) {
		tries.Add(1)
		return nil, errors.New("connection refused")
	}
	end(errors.New("gone"))
	waitFor(t, result)
	if n := tries.Load(); n != reconnectTries {
		t.Errorf("%d tries, want %d", n, reconnectTries)
	}
	line, ended := LastLogEvent()
	if !strings.HasSuffix(line, " stopped: no connection to login1 after 5 tries: connection refused") || !ended {
		t.Errorf("last event = %q, ended %v; want the last reason", line, ended)
	}
	if _, err := ReadPidFile(); !os.IsNotExist(err) {
		t.Errorf("PID file after the end: %v, want none", err)
	}
}

// A host that accepts and drops at once uses up the tries.
func TestAShortTunnelDoesNotStartTheCountAgain(t *testing.T) {
	quickReconnect(t)
	reconnectMax = time.Minute
	reconnectFirst = time.Millisecond
	opened := 0
	dropped := func() (*Tunnel, error) {
		opened++
		tunnel, end := fakeTunnel()
		end(errors.New("dropped"))
		return tunnel, nil
	}
	first, _ := dropped()
	opened = 0
	l := newLink(first, dropped, func(error) {}, func() {})
	if err := l.keep(context.Background()); err == nil || err.Error() != "dropped" || opened != reconnectTries {
		t.Errorf("keep = %v after %d tunnels, want the drop after %d", err, opened, reconnectTries)
	}
}

func TestADialWaitsForTheNewTunnel(t *testing.T) {
	quickReconnect(t)
	first, end := fakeTunnel()
	second, _ := fakeTunnel()
	near, far := net.Pipe()
	defer near.Close()
	defer far.Close()
	second.Dial = func(context.Context, string, string) (net.Conn, error) { return near, nil }
	allow, lost := make(chan struct{}), make(chan struct{})
	l := newLink(first, func() (*Tunnel, error) { <-allow; return second, nil }, func(error) { close(lost) }, func() {})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go l.keep(ctx) //nolint:errcheck
	end(errors.New("gone"))
	<-lost

	short, stop := context.WithTimeout(ctx, 30*time.Millisecond)
	defer stop()
	if _, err := l.Dial(short, "tcp", "far.example:443"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a dial with no tunnel = %v, want its deadline", err)
	}
	close(allow)
	if conn, err := l.Dial(ctx, "tcp", "far.example:443"); err != nil || conn != near {
		t.Errorf("a dial after the reconnect = %v, %v; want the new tunnel's connection", conn, err)
	}
}
