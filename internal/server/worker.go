package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/utils"
)

// maxSocketPath is the longest socket path the kernel takes, without its terminating NUL.
const maxSocketPath = 107

var (
	// ErrSocketPath is a refusal of a socket path that is too long or not absolute.
	ErrSocketPath = errors.New("bad socket path")
	// ErrSocketDir is a refusal of a socket directory that is not the user's own or that others can enter.
	ErrSocketDir = errors.New("bad socket directory")
	// ErrSocketBusy is a refusal to start over a socket that another worker answers on.
	ErrSocketBusy = errors.New("socket already in use")
	// ErrNoListener is a refusal to start with no socket path and no socket from systemd.
	ErrNoListener = errors.New("no socket to serve on")
	// ErrBadInherited is a refusal of a socket from systemd that is not one Unix stream socket.
	ErrBadInherited = errors.New("bad socket from systemd")
)

// firstInheritedFD is the number of the first socket that systemd passes.
const firstInheritedFD = 3

// RunWorker serves the dashboard on the Unix socket at path until SIGTERM or SIGINT.
//   - An empty path means the socket that systemd passes. systemd owns it, so no check applies and it is left in place on exit.
//   - The socket is the login: there is no token, helpers are served under /h/{id}/, and no PID file is written.
//   - The log goes to the worker log file in the state directory, or to stderr when there is none.
//   - It exits after server.worker_idle with no request in flight and no running task.
func RunWorker(path string) error {
	var ln net.Listener
	var err error
	if path == "" {
		ln, err = inheritedListener(os.Getenv, firstInheritedFD)
	} else {
		var lock *os.File
		if ln, lock, err = listenSocket(path); err == nil {
			// The lock is released last, after the socket file is gone.
			defer lock.Close()
			defer os.Remove(path) //nolint:errcheck
		}
	}
	if err != nil {
		return err
	}

	logOut := io.Writer(os.Stderr)
	if logPath := config.GetServerWorkerLogPath(); logPath != "" && utils.EnsureWritableDir(config.GetUserStateDir()) {
		if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, utils.PermFile); err == nil {
			defer f.Close()
			logOut = f
		}
	}

	helper.ForceHelperURL(helper.HelperURLPath)
	return serve(ln, serveOptions{socket: true, report: func(string) {}, logOut: logOut, idle: keyWorkerIdle.Get})
}

// inheritedListener takes the socket that systemd passes as file descriptor fd.
//   - It is for this process only: LISTEN_PID is its pid and LISTEN_FDS is 1.
//   - The socket must be a Unix stream socket.
//   - The descriptor is closed on exec, and the variables are unset, so a child process does not take it for its own.
func inheritedListener(getenv func(string) string, fd int) (net.Listener, error) {
	pid, fds := getenv("LISTEN_PID"), getenv("LISTEN_FDS")
	if pid == "" && fds == "" {
		return nil, fmt.Errorf("%w: give --socket, or start it from a systemd socket unit", ErrNoListener)
	}
	if pid != strconv.Itoa(os.Getpid()) {
		return nil, fmt.Errorf("%w: LISTEN_PID %q is not this process", ErrBadInherited, pid)
	}
	if fds != "1" {
		return nil, fmt.Errorf("%w: LISTEN_FDS is %q, one socket is needed", ErrBadInherited, fds)
	}
	for _, name := range []string{"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES"} {
		os.Unsetenv(name) //nolint:errcheck
	}
	syscall.CloseOnExec(fd)
	f := os.NewFile(uintptr(fd), "systemd socket")
	defer f.Close()
	ln, err := net.FileListener(f)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadInherited, err)
	}
	if ln.Addr().Network() != "unix" {
		ln.Close()
		return nil, fmt.Errorf("%w: it is a %s socket", ErrBadInherited, ln.Addr().Network())
	}
	return ln, nil
}

// checkSocketPath refuses a socket path that is not absolute or that is too long for the kernel.
func checkSocketPath(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("%w: %s is not absolute", ErrSocketPath, path)
	}
	if len(path) > maxSocketPath {
		return fmt.Errorf("%w: %s is %d bytes, the most is %d", ErrSocketPath, path, len(path), maxSocketPath)
	}
	return nil
}

// listenSocket binds a Unix socket at path, and returns the lock file that the worker holds until it exits.
//   - The path is absolute, and its directory is the user's own with no access for others.
//   - The socket is 0600. In a setgid directory it is 0660, so the directory's group can open it.
//   - The lock is PATH.lock, taken exclusively. A second worker cannot take it, so two that start together cannot remove each other's socket.
//   - A socket that answers stops the start. A socket file that refuses connections is left by a dead worker and is replaced.
//   - Any other kind of file at the path is never removed.
func listenSocket(path string) (net.Listener, *os.File, error) {
	if err := checkSocketPath(path); err != nil {
		return nil, nil, err
	}
	if err := checkSocketDir(filepath.Dir(path)); err != nil {
		return nil, nil, err
	}
	lock, err := lockSocket(path)
	if err != nil {
		return nil, nil, err
	}
	if err := clearStaleSocket(path); err != nil {
		lock.Close()
		return nil, nil, err
	}
	// The umask makes the socket mode 0600 from its creation.
	old := syscall.Umask(0o177)
	ln, err := net.Listen("unix", path)
	syscall.Umask(old)
	if err != nil {
		lock.Close()
		return nil, nil, fmt.Errorf("listen on %s: %w", path, err)
	}
	if info, err := os.Stat(filepath.Dir(path)); err == nil && info.Mode()&os.ModeSetgid != 0 {
		if err := os.Chmod(path, 0o660); err != nil {
			ln.Close()
			lock.Close()
			return nil, nil, fmt.Errorf("chmod %s: %w", path, err)
		}
	}
	return ln, lock, nil
}

// lockSocket takes the exclusive lock on PATH.lock without waiting.
// The lock ends when the file is closed or the process exits. The file is never removed.
func lockSocket(path string) (*os.File, error) {
	name := path + ".lock"
	f, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", name, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w: a worker holds %s", ErrSocketBusy, name)
		}
		return nil, fmt.Errorf("lock %s: %w", name, err)
	}
	return f, nil
}

// forwardedProtoKey carries the scheme the front reports to the proxy of a helper.
type forwardedProtoKey struct{}

// withForwardedProto keeps the front's X-Forwarded-Proto, "http" or "https", for the requests the helper proxy forwards.
func withForwardedProto(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch proto := r.Header.Get("X-Forwarded-Proto"); proto {
		case "http", "https":
			r = r.WithContext(context.WithValue(r.Context(), forwardedProtoKey{}, proto))
		}
		next.ServeHTTP(w, r)
	})
}

// checkSocketDir refuses a directory that is not the user's own or that others can enter.
func checkSocketDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrSocketDir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: %s is not a directory", ErrSocketDir, dir)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%w: %s belongs to another user", ErrSocketDir, dir)
	}
	if info.Mode().Perm()&0o007 != 0 {
		return fmt.Errorf("%w: %s lets others in (mode %04o); use chmod o-rwx", ErrSocketDir, dir, info.Mode().Perm())
	}
	return nil
}

// clearStaleSocket removes the socket file at path when no worker answers on it.
func clearStaleSocket(path string) error {
	conn, err := net.DialTimeout("unix", path, time.Second)
	switch {
	case err == nil:
		conn.Close()
		return fmt.Errorf("%w: a worker answers on %s", ErrSocketBusy, path)
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case !errors.Is(err, syscall.ECONNREFUSED):
		return fmt.Errorf("probe %s: %w", path, err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil
	}
	if info.Mode().Type() != fs.ModeSocket {
		return fmt.Errorf("%w: %s exists and is not a socket", ErrSocketPath, path)
	}
	return os.Remove(path)
}

// sameOrigin refuses a request that a page on another origin sent.
//   - It checks the requests that change something and every WebSocket upgrade, since a browser sends the user's logins on both.
//   - An Origin that names another host is refused with 403. A request with no Origin is a command line client and passes.
//   - It does not read Content-Type, since a cross-site form can send JSON as text/plain.
func sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if changesState(r) {
			if origin := r.Header.Get("Origin"); origin != "" && !originIsHost(origin, r.Host) {
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// changesState reports whether r is a method that changes something, or a WebSocket upgrade.
func changesState(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return isWebSocketUpgrade(r)
	}
	return true
}

// originIsHost reports whether the Origin header names host.
// A default port in either is dropped, since a browser leaves it out of the Origin.
func originIsHost(origin, host string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return withoutDefaultPort(u.Scheme, u.Host) == withoutDefaultPort(u.Scheme, host)
}

// withoutDefaultPort lowercases host and drops the port the scheme implies.
func withoutDefaultPort(scheme, host string) string {
	host = strings.ToLower(host)
	switch {
	case scheme == "http":
		return strings.TrimSuffix(host, ":80")
	case scheme == "https":
		return strings.TrimSuffix(host, ":443")
	}
	return host
}
