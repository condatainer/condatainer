package proxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"log/slog"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/utils"
)

// establishTunnel is EstablishTunnel, a variable so a test can name a tunnel.
var establishTunnel = EstablishTunnel

// ReadyReport is what a daemon writes to its parent once the proxy runs. Anything else is why it did not start.
const ReadyReport = "ready"

// ErrPortTaken reports a port that another program listens on.
var ErrPortTaken = errors.New("the port is in use")

// RunDaemon starts a dual-protocol (SOCKS5 + HTTP) proxy on the visible port, in front of an SSH tunnel.
//   - A caller sends token as its password. It is kept in the PID file, and an empty one is replaced by a new one.
//   - localOnly=false is shared mode: the proxy binds 0.0.0.0:port and writes an NFS PID file.
//   - localOnly=true is per-job mode: it binds 127.0.0.1:port and writes a node-local PID file.
//   - reportFd, if > 0, is a pipe back to the parent. The daemon writes ReadyReport once the port, tunnel and PID file are ready, or the error if startup fails, and closes it. The parent blocks on it instead of polling.
//   - A tunnel that is lost is opened again behind the same port and token, for a few tries. The PID file holds since when it is lost.
//   - It blocks until SIGTERM or SIGINT, or until no try is left, then removes the PID file and socket.
//   - A shared proxy writes its events to its log. A per-job proxy prints them to stderr, which is the job log when the parent handed it one.
func RunDaemon(sshDest string, port int, localOnly bool, reportFd int, token string) error {
	var sockPath, pidPath, pidHost string
	if localOnly {
		if _, err := config.EnsureTmpDir(); err != nil {
			return err
		}
		sockPath = LocalSockPath()
		pidPath = LocalPidFilePath()
		pidHost = "127.0.0.1"
	} else {
		sockPath = SockPath()
		pidPath = PidFilePath()
		pidHost, _ = os.Hostname()
	}

	// record notes an event of a shared proxy in its log.
	record := func(event string) {
		if localOnly {
			return
		}
		if err := appendLog(LogPath(), event); err != nil {
			slog.Default().Debug("proxy log not written", "err", err)
		}
	}
	// tell notes an event of a running proxy: in the log of a shared one, on stderr for a per-job one.
	tell := func(print func(string, ...any), event, detail string) {
		if !localOnly {
			record(event + detail)
			return
		}
		print("Proxy %s at %s%s", event, time.Now().Format("2006-01-02 15:04:05"), detail)
	}

	// report writes msg to the parent pipe and closes it.
	var reportPipe *os.File
	if reportFd > 0 {
		reportPipe = os.NewFile(uintptr(reportFd), "report")
	}
	report := func(msg string) {
		if reportPipe == nil {
			return
		}
		fmt.Fprint(reportPipe, msg) //nolint:errcheck
		reportPipe.Close()
		reportPipe = nil
	}

	// failed notes a start that failed, in the log and to the parent.
	failed := func(err error) error {
		record("start failed: " + err.Error())
		report(err.Error())
		return err
	}

	// The port is taken before anything says the proxy runs.
	bind := "0.0.0.0"
	if localOnly {
		bind = "127.0.0.1"
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(bind, strconv.Itoa(port)))
	if err != nil {
		if errors.Is(err, syscall.EADDRINUSE) {
			err = fmt.Errorf("%w: %d", ErrPortTaken, port)
		}
		return failed(err)
	}
	defer ln.Close()

	tunnel, err := establishTunnel(sshDest, sockPath, "")
	if err != nil {
		return failed(fmt.Errorf("no working tunnel to %s: %w", sshDest, err))
	}
	slog.Default().Debug("proxy tunnel established", "method", tunnel.Method)

	if token == "" {
		if token, err = newToken(); err != nil {
			tunnel.Stop()
			return failed(fmt.Errorf("cannot make a token: %w", err))
		}
	}
	// A stop can come as soon as the PID file is there.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	state := ProxyState{
		Host:  pidHost,
		Via:   sshDest,
		Port:  port,
		PID:   os.Getpid(),
		Token: token,
	}
	if err := WritePidFileAt(pidPath, state); err != nil {
		tunnel.Stop()
		return failed(fmt.Errorf("cannot write the PID file: %w", err))
	}
	ctx, cancel := context.WithCancel(context.Background())
	// pidMu keeps a late update from writing the PID file again after its removal.
	var pidMu sync.Mutex
	defer func() {
		cancel()
		pidMu.Lock()
		defer pidMu.Unlock()
		removeOwnPidFile(pidPath, pidHost)
	}()
	setLost := func(since string) {
		pidMu.Lock()
		defer pidMu.Unlock()
		if ctx.Err() != nil || !ownPidFile(pidPath, pidHost) {
			return
		}
		state.LostSince = since
		if err := WritePidFileAt(pidPath, state); err != nil {
			slog.Default().Debug("proxy PID file not updated", "err", err)
		}
	}

	record(fmt.Sprintf("started on port %d via %s", port, sshDest))
	report(ReadyReport)

	l := newLink(tunnel,
		func() (*Tunnel, error) { return establishTunnel(sshDest, sockPath, "") },
		func(why error) {
			tell(utils.PrintWarning, "lost its connection to "+sshDest, fmt.Sprintf(" and is reconnecting: %v", why))
			setLost(time.Now().Format("2006-01-02 15:04:05"))
		},
		func() {
			tell(utils.PrintMessage, "reconnected to "+sshDest, "")
			setLost("")
		})
	kept := make(chan struct{})
	go func() {
		defer close(kept)
		if err := l.keep(ctx); err != nil {
			tell(utils.PrintWarning, "stopped", fmt.Sprintf(": no connection to %s after %d tries: %v", sshDest, reconnectTries, err))
			cancel()
		}
	}()
	go func() {
		select {
		case s := <-sig:
			tell(utils.PrintMessage, "stopped", ": signal "+s.String())
			cancel()
		case <-ctx.Done():
		}
	}()

	err = RunProxy(ctx, ln, l.Dial, token)
	if err != nil {
		tell(utils.PrintWarning, "stopped", ": "+err.Error())
	}
	cancel()
	// A try to reconnect can take longer than a stop waits. The end of the process closes it.
	select {
	case <-kept:
	case <-time.After(time.Second):
	}
	return err
}

// Tunnel is an open tunnel to a host.
//   - Done is closed when the tunnel ends, whoever ended it. Why says why, once Done is closed.
type Tunnel struct {
	Dial   DialFunc
	Stop   func()
	Done   <-chan struct{}
	Method string // go-ssh or ssh/unix-sock
	why    *cause
}

// Why is the reason the tunnel ended on its own, and nil before Done is closed.
func (t *Tunnel) Why() error {
	select {
	case <-t.Done:
		return t.why.err
	default:
		return nil
	}
}

// cause holds the first reason set. It is set before Done closes and read after, so no lock guards it.
type cause struct {
	once sync.Once
	err  error
}

func (c *cause) set(err error) { c.once.Do(func() { c.err = err }) }

// tunnelStartTimeout is how long a system ssh -D gets to open its listener.
const tunnelStartTimeout = 10 * time.Second

// forwardable matches a path that ssh -L takes as it is. A colon, a percent sign or a dollar sign has a meaning of its own there.
var forwardable = regexp.MustCompile(`^/[A-Za-z0-9/._+=,@-]+$`)

// startSocksSSH runs `ssh -D sockPath <sshArgs>` and waits for the listener on the Unix socket.
//   - A non-empty appSocket on the node is forwarded to a socket next to sockPath, and Dial reaches it as network "unix".
//   - ssh accepts a connection to that socket before it knows whether the node's side answers. One that does not answer is closed.
//
// It gives up as soon as ssh exits, naming what ssh printed, rather than waiting out the timeout.
// The socket is removed on stop and on failure.
func startSocksSSH(sockPath, appSocket string, sshArgs []string) (*Tunnel, error) {
	var stderr bytes.Buffer
	args := []string{"-D", sockPath}
	appLocal := filepath.Join(filepath.Dir(sockPath), "app.sock")
	if forwardable.MatchString(appSocket) && forwardable.MatchString(appLocal) {
		// Before -D, so the socket exists once the SOCKS listener answers.
		args = append([]string{"-L", appLocal + ":" + appSocket}, args...)
	} else {
		appSocket = ""
	}
	cmd := exec.Command("ssh", append(args, sshArgs...)...)
	// Pdeathsig: if the daemon itself dies (crash, OOM-kill) before stop()
	// runs, the kernel kills this ssh process directly instead of leaving
	// it holding the tunnel open.
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	exited := make(chan struct{})
	why := &cause{}
	go func() {
		err := cmd.Wait()
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			why.set(fmt.Errorf("ssh exited: %s", msg))
		} else {
			why.set(fmt.Errorf("ssh exited: %v", err))
		}
		close(exited)
	}()

	var once sync.Once
	stop := func() {
		once.Do(func() {
			cmd.Process.Kill()  //nolint:errcheck
			os.Remove(sockPath) //nolint:errcheck
			if appSocket != "" {
				os.Remove(appLocal) //nolint:errcheck
			}
		})
	}

	deadline := time.Now().Add(tunnelStartTimeout)
	for {
		if c, err := net.DialTimeout("unix", sockPath, 200*time.Millisecond); err == nil {
			c.Close()
			socks := dialViaSocks5(sockPath)
			dial := func(ctx context.Context, network, target string) (net.Conn, error) {
				if network != "unix" {
					return socks(ctx, network, target)
				}
				if appSocket == "" || target != appSocket {
					return nil, fmt.Errorf("ssh does not forward the socket %s", target)
				}
				return (&net.Dialer{}).DialContext(ctx, "unix", appLocal)
			}
			return &Tunnel{Dial: dial, Stop: stop, Done: exited, why: why}, nil
		}
		if time.Now().After(deadline) {
			stop()
			return nil, fmt.Errorf("listener did not open within %s", tunnelStartTimeout)
		}
		select {
		case <-exited:
			stop()
			return nil, fmt.Errorf("ssh exited: %s", strings.TrimSpace(stderr.String()))
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// ErrSocketDirNotPrivate is a socket directory that is not the user's own with mode 0700.
var ErrSocketDirNotPrivate = errors.New("tunnel socket directory is not private")

// privateDir makes dir with mode 0700, and refuses one that is not a directory of the user's with exactly that mode.
func privateDir(dir string) error {
	if err := utils.MkdirAllShared(filepath.Dir(dir)); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode().Perm() != 0o700 || !ok || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%w: %s", ErrSocketDirNotPrivate, dir)
	}
	return nil
}

// EstablishTunnel creates a tunnel through sshDest by trying two methods in order.
//   - The tunnel's Method labels the one that worked, for logging.
//   - sockPath is where the `ssh -D` Unix socket goes, so concurrent tunnels need distinct paths. Its directory must be the user's own with mode 0700, since ssh's SOCKS listener takes no login.
//   - appSocket is a Unix socket on the node that Dial must reach as network "unix", or "". The Go library reaches any socket there.
//   - 1. The Go SSH library with non-interactive auth (hostbased or publickey).
//   - 2. System `ssh -D` on a Unix socket, with `-L` for appSocket.
func EstablishTunnel(sshDest, sockPath, appSocket string) (*Tunnel, error) {
	var errs []string

	// Option 1: Go SSH with non-interactive auth
	slog.Default().Debug("proxy tunnel: trying go-ssh", "dest", sshDest)
	t, err := DialGoSSH(sshDest)
	if err == nil {
		t.Method = "go-ssh"
		return t, nil
	}
	slog.Default().Debug("proxy tunnel: go-ssh failed", "err", err)
	errs = append(errs, "go-ssh: "+err.Error())

	sshArgs := []string{
		"-N",
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=no",
		"-o", "ServerAliveInterval=60",
		"-o", "ServerAliveCountMax=3",
		sshDest,
	}

	// Option 2: system ssh -D Unix socket
	slog.Default().Debug("proxy tunnel: trying ssh/unix-sock", "dest", sshDest, "sock", sockPath)
	if err = privateDir(filepath.Dir(sockPath)); err == nil {
		os.Remove(sockPath) //nolint:errcheck
		t, err = startSocksSSH(sockPath, appSocket, sshArgs)
	}
	if err == nil {
		t.Method = "ssh/unix-sock"
		return t, nil
	}
	slog.Default().Debug("proxy tunnel: ssh/unix-sock failed", "err", err)
	errs = append(errs, "ssh/unix-sock: "+err.Error())
	return nil, fmt.Errorf("all tunnel methods failed: %s", strings.Join(errs, "; "))
}

// dialViaSocks5 returns a DialFunc that reaches targets through the SOCKS5 listener of ssh on a Unix socket.
func dialViaSocks5(sockPath string) DialFunc {
	return func(ctx context.Context, network, target string) (net.Conn, error) {
		host, portStr, err := net.SplitHostPort(target)
		if err != nil {
			return nil, err
		}
		p, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil {
			return nil, fmt.Errorf("invalid port %q: %w", portStr, err)
		}

		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
		if err != nil {
			return nil, err
		}
		// The handshake ends when ctx does. A handshake that finishes first leaves the connection open and without a deadline.
		if deadline, ok := ctx.Deadline(); ok {
			conn.SetDeadline(deadline) //nolint:errcheck
		}
		stop := context.AfterFunc(ctx, func() { conn.Close() })
		ok := false
		defer func() {
			if !ok {
				stop()
			}
		}()

		// SOCKS5 no-auth greeting
		if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
			conn.Close()
			return nil, err
		}
		resp := make([]byte, 2)
		if _, err := io.ReadFull(conn, resp); err != nil || resp[0] != 0x05 || resp[1] != 0x00 {
			conn.Close()
			return nil, fmt.Errorf("socks5 handshake failed")
		}

		// CONNECT request with domain name
		req := []byte{0x05, 0x01, 0x00, 0x03, byte(len(host))}
		req = append(req, []byte(host)...)
		port := uint16(p)
		req = append(req, byte(port>>8), byte(port))
		if _, err := conn.Write(req); err != nil {
			conn.Close()
			return nil, err
		}

		// Response: 4-byte header + variable bound address
		hdr := make([]byte, 4)
		if _, err := io.ReadFull(conn, hdr); err != nil || hdr[1] != 0x00 {
			conn.Close()
			return nil, fmt.Errorf("socks5 CONNECT failed: status %d", hdr[1])
		}
		switch hdr[3] {
		case 0x01:
			io.ReadFull(conn, make([]byte, 6)) //nolint:errcheck
		case 0x03:
			l := make([]byte, 1)
			io.ReadFull(conn, l)                         //nolint:errcheck
			io.ReadFull(conn, make([]byte, int(l[0])+2)) //nolint:errcheck
		case 0x04:
			io.ReadFull(conn, make([]byte, 18)) //nolint:errcheck
		}
		if !stop() {
			conn.Close()
			return nil, ctx.Err()
		}
		ok = true
		conn.SetDeadline(time.Time{}) //nolint:errcheck
		return conn, nil
	}
}
