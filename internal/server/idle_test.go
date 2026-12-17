package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestIdleTrackerCountsRequestsNotConnections(t *testing.T) {
	tr := newIdleTracker()
	release := make(chan struct{})
	entered := make(chan struct{})
	h := tr.wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
	}))
	done := make(chan struct{})
	go func() {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
		close(done)
	}()
	<-entered
	time.Sleep(20 * time.Millisecond)
	if got := tr.idleFor(); got != 0 {
		t.Errorf("idle for %v while a request is open, want 0", got)
	}
	close(release)
	<-done
	time.Sleep(20 * time.Millisecond)
	if got := tr.idleFor(); got < 20*time.Millisecond {
		t.Errorf("idle for %v after the request returned, want at least 20ms", got)
	}
}

func TestTasksRunningUntilFinished(t *testing.T) {
	s := &srv{}
	if s.tasksRunning() {
		t.Fatal("a server with no task reports one running")
	}
	s.tasks.Store("a", &taskEntry{})
	if !s.tasksRunning() {
		t.Error("a task not finished is not reported running")
	}
	s.scheduleTaskCleanup("a")
	if s.tasksRunning() {
		t.Error("a finished task is still reported running")
	}
}

// runWorker serves on a socket in a temp directory with the given idle limit, and returns when serve does.
func runWorker(t *testing.T, limit time.Duration) (sock string, exited <-chan error) {
	t.Helper()
	idleCheckEvery = 10 * time.Millisecond
	t.Cleanup(func() { idleCheckEvery = 10 * time.Second })
	sock = filepath.Join(socketDir(t), "w.sock")
	ln, lock, err := listenSocket(sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lock.Close() })
	ch := make(chan error, 1)
	go func() {
		ch <- serve(ln, serveOptions{socket: true, report: func(string) {}, logOut: io.Discard, idle: func() time.Duration { return limit }})
	}()
	return sock, ch
}

func TestWorkerExitsWhenIdle(t *testing.T) {
	_, exited := runWorker(t, 150*time.Millisecond)
	select {
	case err := <-exited:
		if err != nil {
			t.Errorf("serve returned %v after an idle exit", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an idle worker did not exit")
	}
}

func TestWorkerStaysWhileAPageIsOpen(t *testing.T) {
	sock, exited := runWorker(t, 150*time.Millisecond)
	client := &http.Client{Transport: &http.Transport{DialContext: dialSocket(sock)}}
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://w/api/events", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	select {
	case <-exited:
		t.Fatal("the worker exited while the event stream was open")
	case <-time.After(600 * time.Millisecond):
	}
	cancel()
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker did not exit after the page closed")
	}
}

func dialSocket(path string) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}
}

func TestWorkerWithNoLimitStays(t *testing.T) {
	_, exited := runWorker(t, 0)
	select {
	case <-exited:
		t.Fatal("a worker with a limit of 0 exited")
	case <-time.After(400 * time.Millisecond):
	}
}
