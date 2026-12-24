package proxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	execChunk        = 16384
	execQueueLen     = 256
	execReadyTimeout = 30 * time.Second
	execStderrKeep   = 2048
)

// Liveness limits. They are variables so tests can shorten them.
//   - A ping goes out every execPingInterval, and a relay silent for execDeadAfter is killed.
//   - A dial waits execAckTimeout for the node to answer. The node's own dial gives up after 10 s, so a longer wait means the relay is dead.
var (
	execPingInterval = 30 * time.Second
	execDeadAfter    = 90 * time.Second
	execAckTimeout   = 15 * time.Second
)

var (
	errExecEnded      = errors.New("exec tunnel ended")
	errExecAckTimeout = errors.New("exec tunnel: node did not answer a dial")
	errExecSilent     = errors.New("exec tunnel: node stopped answering")
)

// DialViaExec runs cmd, which must end up running RunExecRelay on the node of a
// running job, and returns a DialFunc that reaches loopback ports and Unix
// sockets there through it. done closes when the command exits.
//   - The command runs in its own process group, and a dead relay is killed as a group.
//   - A relay that stays silent, or a dial the node never answers, kills the command.
func DialViaExec(cmd []string) (DialFunc, func(), <-chan struct{}, error) {
	if len(cmd) == 0 {
		return nil, nil, nil, errors.New("exec tunnel: empty command")
	}
	c := exec.Command(cmd[0], cmd[1:]...)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderr := &tailBuffer{}
	c.Stderr = stderr
	in, err := c.StdinPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	out, err := c.StdoutPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	if err := c.Start(); err != nil {
		return nil, nil, nil, fmt.Errorf("exec tunnel: %w", err)
	}

	m := &execMux{
		stdin: in,
		conns: make(map[string]*execConn),
		ready: make(chan struct{}),
		done:  make(chan struct{}),
	}
	m.pingEvery, m.deadAfter, m.ackTimeout = execPingInterval, execDeadAfter, execAckTimeout
	m.lastSeen.Store(time.Now().UnixNano())
	stop := func() {
		m.killOnce.Do(func() {
			in.Close() //nolint:errcheck
			if syscall.Kill(-c.Process.Pid, syscall.SIGKILL) != nil {
				_ = c.Process.Kill()
			}
		})
	}
	m.kill = stop
	go m.readLoop(c, bufio.NewReaderSize(out, 64<<10))

	select {
	case <-m.ready:
	case <-m.done:
		return nil, nil, nil, fmt.Errorf("exec tunnel: relay exited: %s", stderr.String())
	case <-time.After(execReadyTimeout):
		stop()
		return nil, nil, nil, fmt.Errorf("exec tunnel: relay not ready after %s: %s", execReadyTimeout, stderr.String())
	}
	go m.pingLoop()
	return m.dial, stop, m.done, nil
}

// execConn is one proxied connection: srv is the end the mux drives, and the
// caller holds the other end of the net.Pipe.
type execConn struct {
	id  string
	srv net.Conn
	ack chan bool   // true: connected, false: refused
	out chan []byte // node -> caller; closed by the read loop only
}

type execMux struct {
	stdin io.Writer
	wmu   sync.Mutex // one frame per write
	mu    sync.Mutex // guards conns
	conns map[string]*execConn
	next  atomic.Uint64
	ready chan struct{}
	done  chan struct{}

	pingEvery, deadAfter, ackTimeout time.Duration // the liveness limits this relay started with

	lastSeen atomic.Int64 // unix nanoseconds of the last frame from the node
	kill     func()       // kills the relay command; safe to call more than once
	killOnce sync.Once
}

// pingLoop pings the node every pingEvery and kills the relay once the node
// has sent no frame for deadAfter.
//   - Every frame from the node counts as a sign of life, a ping answer included.
//   - The ping is sent from its own goroutine, so a full stdin pipe cannot keep the check from running.
func (m *execMux) pingLoop() {
	t := time.NewTicker(m.pingEvery)
	defer t.Stop()
	for {
		select {
		case <-m.done:
			return
		case <-t.C:
			silent := time.Since(time.Unix(0, m.lastSeen.Load()))
			if silent > m.deadAfter {
				slog.Default().Warn("exec tunnel: node sent nothing, closing", "silent", silent.Round(time.Second), "err", errExecSilent)
				m.kill()
				return
			}
			go m.send(frame{op: "P"})
		}
	}
}

func (m *execMux) send(f frame) {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	_ = writeFrame(m.stdin, f)
}

func (m *execMux) lookup(id string) *execConn {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conns[id]
}

func (m *execMux) forget(c *execConn) {
	m.mu.Lock()
	delete(m.conns, c.id)
	m.mu.Unlock()
}

// readLoop delivers frames from the node until the relay exits, then fails every
// open connection. It is the only sender on, and closer of, each conn's out.
func (m *execMux) readLoop(cmd *exec.Cmd, r *bufio.Reader) {
	var readyOnce sync.Once
	for {
		f, err := readFrame(r)
		if err != nil {
			break
		}
		m.lastSeen.Store(time.Now().UnixNano())
		if f.op == "R" {
			readyOnce.Do(func() { close(m.ready) })
			continue
		}
		if f.op == "P" {
			continue
		}
		c := m.lookup(f.id)
		if c == nil {
			continue
		}
		switch f.op {
		case "A":
			c.ack <- true
		case "D":
			c.out <- f.data
		case "C":
			select {
			case c.ack <- false:
			default:
			}
			m.forget(c)
			close(c.out)
		}
	}
	_ = cmd.Wait()
	close(m.done)
	m.mu.Lock()
	open := m.conns
	m.conns = make(map[string]*execConn)
	m.mu.Unlock()
	for _, c := range open {
		select {
		case c.ack <- false:
		default:
		}
		close(c.out)
	}
}

// openFrame returns the frame, with no id yet, that opens target on the node.
// A socket path is escaped, since a frame splits at spaces and ends at a newline.
func openFrame(network, target string) (frame, error) {
	if network == "unix" {
		if !filepath.IsAbs(target) {
			return frame{}, fmt.Errorf("exec tunnel: socket path %q is not absolute", target)
		}
		return frame{op: "U", arg: url.PathEscape(target)}, nil
	}
	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		return frame{}, err
	}
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return frame{}, fmt.Errorf("exec tunnel reaches only loopback on the node, not %q", host)
	}
	if _, err := strconv.ParseUint(portStr, 10, 16); err != nil {
		return frame{}, fmt.Errorf("invalid port %q: %w", portStr, err)
	}
	return frame{op: "O", arg: portStr}, nil
}

func (m *execMux) dial(ctx context.Context, network, target string) (net.Conn, error) {
	open, err := openFrame(network, target)
	if err != nil {
		return nil, err
	}
	select {
	case <-m.done:
		return nil, errExecEnded
	default:
	}

	cli, srv := net.Pipe()
	c := &execConn{
		id:  strconv.FormatUint(m.next.Add(1), 10),
		srv: srv,
		ack: make(chan bool, 1),
		out: make(chan []byte, execQueueLen),
	}
	m.mu.Lock()
	m.conns[c.id] = c
	m.mu.Unlock()
	open.id = c.id
	m.send(open)

	fail := func(err error) (net.Conn, error) {
		m.send(frame{op: "C", id: c.id})
		m.forget(c)
		cli.Close() //nolint:errcheck
		srv.Close() //nolint:errcheck
		return nil, err
	}
	timeout := time.NewTimer(m.ackTimeout)
	defer timeout.Stop()
	select {
	case ok := <-c.ack:
		if !ok {
			return fail(fmt.Errorf("connection to %s refused on the node", target))
		}
	case <-ctx.Done():
		return fail(ctx.Err())
	case <-m.done:
		return fail(errExecEnded)
	case <-timeout.C:
		slog.Default().Warn("exec tunnel: node did not answer a dial, closing", "target", target, "after", m.ackTimeout)
		m.kill()
		return fail(errExecAckTimeout)
	}
	go c.writeLoop()
	go m.upLoop(c)
	return cli, nil
}

// writeLoop copies node data to the caller, then closes the pipe once the node
// has closed the connection.
func (c *execConn) writeLoop() {
	for b := range c.out {
		if _, err := c.srv.Write(b); err != nil {
			for range c.out { // caller is gone: discard until the node closes
			}
			break
		}
	}
	c.srv.Close() //nolint:errcheck
}

// upLoop copies the caller's data to the node until the caller closes.
func (m *execMux) upLoop(c *execConn) {
	buf := make([]byte, execChunk)
	for {
		n, err := c.srv.Read(buf)
		if n > 0 {
			m.send(frame{op: "D", id: c.id, data: buf[:n]})
		}
		if err != nil {
			break
		}
	}
	m.send(frame{op: "C", id: c.id}) // the node answers "C" once the service closes
}

// tailBuffer keeps the last execStderrKeep bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > execStderrKeep {
		t.buf = t.buf[len(t.buf)-execStderrKeep:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}
