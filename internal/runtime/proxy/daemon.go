package proxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"log/slog"

	"github.com/condatainer/condatainer/internal/utils"
)

// establishTunnel is EstablishTunnel, a variable so a test can name a tunnel.
var establishTunnel = EstablishTunnel

// RunDaemon starts a dual-protocol (SOCKS5 + HTTP CONNECT) proxy on the visible port, in front of an SSH tunnel.
//   - localOnly=false is shared mode: the proxy binds 0.0.0.0:port and writes an NFS PID file.
//   - localOnly=true is per-job mode: it binds 127.0.0.1:port and writes a node-local PID file.
//   - reportFd, if > 0, is a pipe back to the parent. The daemon closes it once the tunnel and PID file are ready, or writes an error first if startup fails. The parent blocks on it instead of polling.
//   - It blocks until SIGTERM or SIGINT or the tunnel ends, then removes the PID file and socket.
//   - A shared proxy appends its start and its end, with the reason, to its log. A per-job proxy prints its end to stderr, which is the job log when the parent handed it one.
func RunDaemon(sshDest string, port int, localOnly bool, reportFd int) error {
	var sockPath, pidPath, pidHost string
	if localOnly {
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
	// ended notes the end of the proxy once. A per-job proxy prints it, as a warning when the tunnel ended.
	var endOnce sync.Once
	ended := func(reason string, tunnelEnded bool) {
		endOnce.Do(func() {
			if !localOnly {
				record("stopped: " + reason)
				return
			}
			if tunnelEnded {
				utils.PrintWarning("Proxy stopped at %s: %s", time.Now().Format("2006-01-02 15:04:05"), reason)
			} else {
				utils.PrintMessage("Proxy stopped at %s: %s", time.Now().Format("2006-01-02 15:04:05"), reason)
			}
		})
	}

	// report writes msg to the parent pipe and closes it. Empty msg = success (EOF).
	var reportPipe *os.File
	if reportFd > 0 {
		reportPipe = os.NewFile(uintptr(reportFd), "report")
	}
	report := func(msg string) {
		if reportPipe == nil {
			return
		}
		if msg != "" {
			fmt.Fprint(reportPipe, msg) //nolint:errcheck
		}
		reportPipe.Close()
		reportPipe = nil
	}

	tunnel, err := establishTunnel(sshDest, sockPath)
	if err != nil {
		msg := fmt.Sprintf("no working tunnel to %s: %v", sshDest, err)
		record("start failed: " + msg)
		report(msg)
		return fmt.Errorf("no working tunnel to %s: %w", sshDest, err)
	}
	defer tunnel.Stop()
	slog.Default().Debug("proxy tunnel established", "method", tunnel.Method)

	if err := WritePidFileAt(pidPath, ProxyState{
		Host: pidHost,
		Via:  sshDest,
		Port: port,
		PID:  os.Getpid(),
	}); err != nil {
		record(fmt.Sprintf("start failed: failed to write PID file: %v", err))
		report(fmt.Sprintf("failed to write PID file: %v", err))
		return fmt.Errorf("failed to write PID file: %w", err)
	}
	defer os.Remove(pidPath)

	record(fmt.Sprintf("started on port %d via %s", port, sshDest))
	// Signal parent: tunnel up and PID file written.
	report("")

	ctx, cancel := context.WithCancel(context.Background())
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		select {
		case s := <-sig:
			ended("signal "+s.String(), false)
		case <-tunnel.Done: // tunnel exited unexpectedly
			ended(fmt.Sprintf("tunnel closed: %v", tunnel.Why()), true)
		}
		cancel()
		tunnel.Stop()
	}()

	bind := "0.0.0.0"
	if localOnly {
		bind = "127.0.0.1"
	}
	err = RunProxy(ctx, fmt.Sprintf("%s:%d", bind, port), tunnel.Dial)
	if err != nil {
		ended(err.Error(), true)
	}
	return err
}

// Tunnel is an open tunnel to a host.
//   - Done is closed when the tunnel ends, whoever ended it. Why says why, once Done is closed.
type Tunnel struct {
	Dial   DialFunc
	Stop   func()
	Done   <-chan struct{}
	Method string // go-ssh, ssh/unix-sock or ssh/tcp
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

// startSocksSSH runs `ssh -D listen <sshArgs>` and waits for the listener at
// (network, addr). It gives up as soon as ssh exits, naming what ssh printed,
// rather than waiting out the timeout. cleanup runs on stop and on failure.
func startSocksSSH(listen, network, addr string, sshArgs []string, cleanup func()) (*Tunnel, error) {
	var stderr bytes.Buffer
	cmd := exec.Command("ssh", append([]string{"-D", listen}, sshArgs...)...)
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
			cmd.Process.Kill() //nolint:errcheck
			cleanup()
		})
	}

	deadline := time.Now().Add(tunnelStartTimeout)
	for {
		if c, err := net.DialTimeout(network, addr, 200*time.Millisecond); err == nil {
			c.Close()
			return &Tunnel{Dial: dialViaSocks5(network, addr), Stop: stop, Done: exited, why: why}, nil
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

// EstablishTunnel creates a tunnel through sshDest by trying three methods in order.
//   - The tunnel's Method labels the one that worked, for logging.
//   - sockPath is where the `ssh -D` Unix socket goes, so concurrent tunnels need distinct paths.
//   - 1. The Go SSH library with non-interactive auth (hostbased or publickey).
//   - 2. System `ssh -D` on a Unix socket.
//   - 3. System `ssh -D` on 127.0.0.1, for older OpenSSH.
func EstablishTunnel(sshDest, sockPath string) (*Tunnel, error) {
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
	os.Remove(sockPath) //nolint:errcheck
	t, err = startSocksSSH(sockPath, "unix", sockPath, sshArgs, func() { os.Remove(sockPath) })
	if err == nil {
		t.Method = "ssh/unix-sock"
		return t, nil
	}
	slog.Default().Debug("proxy tunnel: ssh/unix-sock failed", "err", err)
	errs = append(errs, "ssh/unix-sock: "+err.Error())

	// Option 3: system ssh -D TCP port (127.0.0.1)
	slog.Default().Debug("proxy tunnel: trying ssh/tcp", "dest", sshDest)
	innerPort, err := FreePort()
	if err != nil {
		errs = append(errs, "ssh/tcp free port: "+err.Error())
		return nil, fmt.Errorf("all tunnel methods failed: %s", strings.Join(errs, "; "))
	}
	innerAddr := fmt.Sprintf("127.0.0.1:%d", innerPort)
	t, err = startSocksSSH(innerAddr, "tcp", innerAddr, sshArgs, func() {})
	if err != nil {
		slog.Default().Debug("proxy tunnel: ssh/tcp failed", "err", err)
		errs = append(errs, "ssh/tcp: "+err.Error())
		return nil, fmt.Errorf("all tunnel methods failed: %s", strings.Join(errs, "; "))
	}
	t.Method = "ssh/tcp"
	return t, nil
}

// dialViaSocks5 returns a DialFunc that reaches targets through a SOCKS5 proxy.
// sockNet is "unix" for a Unix socket or "tcp" for a TCP address.
func dialViaSocks5(sockNet, sockAddr string) DialFunc {
	return func(ctx context.Context, network, target string) (net.Conn, error) {
		host, portStr, err := net.SplitHostPort(target)
		if err != nil {
			return nil, err
		}
		p, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil {
			return nil, fmt.Errorf("invalid port %q: %w", portStr, err)
		}

		conn, err := (&net.Dialer{}).DialContext(ctx, sockNet, sockAddr)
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
