package server

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/condatainer/condatainer/internal/helper"
)

// socketDir returns a private directory short enough for a socket path.
func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "cnt-sock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestListenSocketIsPrivate(t *testing.T) {
	path := filepath.Join(socketDir(t), "s.sock")
	ln, lock, err := listenSocket(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	defer lock.Close()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("socket mode = %04o, want 0600", got)
	}
}

func TestListenSocketRefusals(t *testing.T) {
	open := socketDir(t)
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	regular := filepath.Join(socketDir(t), "file")
	if err := os.WriteFile(regular, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	busyPath := filepath.Join(socketDir(t), "s.sock")
	busy, busyLock, err := listenSocket(busyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	defer busyLock.Close()

	tests := []struct {
		name string
		path string
		want error
	}{
		{"relative path", "s.sock", ErrSocketPath},
		{"path too long", filepath.Join(socketDir(t), strings.Repeat("x", maxSocketPath)), ErrSocketPath},
		{"directory others can enter", filepath.Join(open, "s.sock"), ErrSocketDir},
		{"missing directory", filepath.Join(socketDir(t), "none", "s.sock"), ErrSocketDir},
		{"regular file at the path", regular, ErrSocketPath},
		{"another worker answers", busyPath, ErrSocketBusy},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := listenSocket(tc.path); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
	if _, err := os.Stat(regular); err != nil {
		t.Errorf("the regular file was removed: %v", err)
	}
	if conn, err := net.Dial("unix", busyPath); err != nil {
		t.Errorf("the running worker's socket was removed: %v", err)
	} else {
		conn.Close()
	}
}

func TestListenSocketReplacesStaleFile(t *testing.T) {
	path := filepath.Join(socketDir(t), "s.sock")
	first, firstLock, err := listenSocket(path)
	if err != nil {
		t.Fatal(err)
	}
	// A killed worker leaves its file and its lock ends: close both without removing the file.
	first.(*net.UnixListener).SetUnlinkOnClose(false)
	first.Close()
	firstLock.Close()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("setup: the stale file is gone: %v", err)
	}

	ln, lock, err := listenSocket(path)
	if err != nil {
		t.Fatalf("a stale socket file stopped the start: %v", err)
	}
	ln.Close()
	lock.Close()
}

func TestSameOrigin(t *testing.T) {
	h := sameOrigin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	tests := []struct {
		name    string
		method  string
		host    string
		headers map[string]string
		want    int
	}{
		{"post from the same origin", "POST", "localhost:8000", map[string]string{"Origin": "http://localhost:8000"}, 200},
		{"post from another host", "POST", "localhost:8000", map[string]string{"Origin": "http://evil.example"}, 403},
		{"post from another port", "POST", "localhost:8000", map[string]string{"Origin": "http://localhost:9000"}, 403},
		{"post from an opaque origin", "POST", "localhost:8000", map[string]string{"Origin": "null"}, 403},
		{"post with no origin", "POST", "localhost:8000", nil, 200},
		{"delete from another host", "DELETE", "localhost:8000", map[string]string{"Origin": "http://evil.example"}, 403},
		{"default https port left out", "POST", "cnt.example.org:443", map[string]string{"Origin": "https://cnt.example.org"}, 200},
		{"host compared without case", "POST", "CNT.example.org", map[string]string{"Origin": "https://cnt.example.org"}, 200},
		{"get from another host", "GET", "localhost:8000", map[string]string{"Origin": "http://evil.example"}, 200},
		{"websocket from another host", "GET", "localhost:8000", map[string]string{"Origin": "http://evil.example", "Upgrade": "websocket"}, 403},
		{"websocket from the same origin", "GET", "localhost:8000", map[string]string{"Origin": "http://localhost:8000", "Upgrade": "websocket"}, 200},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/api/x", nil)
			req.Host = tc.host
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Errorf("status = %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

func TestListenSocketInSetgidDirectoryIsGroupOpen(t *testing.T) {
	dir := socketDir(t)
	if err := os.Chmod(dir, 0o750|os.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "s.sock")
	ln, lock, err := listenSocket(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	defer lock.Close()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o660 {
		t.Errorf("socket mode = %04o, want 0660", got)
	}
}

func TestForwardedProtoReachesTheHelper(t *testing.T) {
	p := newPathServer(t, helper.URLModeStrip)
	h := withForwardedProto(http.HandlerFunc(p.s.servePathProxy))
	for _, tc := range []struct{ sent, want string }{
		{"https", "https"},
		{"", "http"},
		{"ftp", "http"},
	} {
		req := httptest.NewRequest("GET", "http://dash/h/"+pathTestID+"/x", nil)
		if tc.sent != "" {
			req.Header.Set("X-Forwarded-Proto", tc.sent)
		}
		h.ServeHTTP(httptest.NewRecorder(), req)
		got := (<-p.last).header.Get("X-Forwarded-Proto")
		if got != tc.want {
			t.Errorf("sent %q: helper saw %q, want %q", tc.sent, got, tc.want)
		}
	}
}

// passedSocket returns a listening Unix socket and a descriptor number that refers to it.
func passedSocket(t *testing.T, network, addr string) (net.Listener, int) {
	t.Helper()
	ln, err := net.Listen(network, addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var f *os.File
	switch l := ln.(type) {
	case *net.UnixListener:
		f, err = l.File()
	case *net.TCPListener:
		f, err = l.File()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return ln, int(f.Fd())
}

// dupFD returns a copy of fd, since inheritedListener closes the descriptor it is given.
func dupFD(t *testing.T, fd int) int {
	t.Helper()
	n, err := syscall.Dup(fd)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestInheritedListenerServesThePassedSocket(t *testing.T) {
	path := filepath.Join(socketDir(t), "s.sock")
	_, fd := passedSocket(t, "unix", path)
	env := map[string]string{"LISTEN_PID": strconv.Itoa(os.Getpid()), "LISTEN_FDS": "1"}
	ln, err := inheritedListener(func(k string) string { return env[k] }, dupFD(t, fd))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		c, _ := ln.Accept()
		c.Close()
		close(done)
	}()
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	<-done
	ln.Close()
	if _, err := os.Stat(path); err != nil {
		t.Errorf("closing the worker's listener removed the socket file: %v", err)
	}
}

func TestInheritedListenerRefusals(t *testing.T) {
	_, unixFD := passedSocket(t, "unix", filepath.Join(socketDir(t), "s.sock"))
	_, tcpFD := passedSocket(t, "tcp", "127.0.0.1:0")
	pipe, _, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pipe.Close() })
	me := strconv.Itoa(os.Getpid())
	tests := []struct {
		name string
		env  map[string]string
		fd   int
		want error
	}{
		{"no variables", nil, unixFD, ErrNoListener},
		{"another process", map[string]string{"LISTEN_PID": "1", "LISTEN_FDS": "1"}, unixFD, ErrBadInherited},
		{"two sockets", map[string]string{"LISTEN_PID": me, "LISTEN_FDS": "2"}, unixFD, ErrBadInherited},
		{"a tcp socket", map[string]string{"LISTEN_PID": me, "LISTEN_FDS": "1"}, tcpFD, ErrBadInherited},
		{"not a socket", map[string]string{"LISTEN_PID": me, "LISTEN_FDS": "1"}, int(pipe.Fd()), ErrBadInherited},
	}
	for _, tc := range tests {
		_, err := inheritedListener(func(k string) string { return tc.env[k] }, dupFD(t, tc.fd))
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestListenSocketLockStopsASecondWorker(t *testing.T) {
	path := filepath.Join(socketDir(t), "s.sock")
	_, lock, err := listenSocket(path)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	// The first worker's socket file is gone, as when it has not yet bound: the lock alone stops the second.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, _, err := listenSocket(path); !errors.Is(err, ErrSocketBusy) {
		t.Fatalf("a second worker took the lock: %v", err)
	}
	if _, err := os.Lstat(path + ".lock"); err != nil {
		t.Errorf("the lock file was removed: %v", err)
	}
}
