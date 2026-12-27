package proxy

import (
	"bufio"
	"io"
	"net"
	"net/url"
	"sync"
	"time"
)

type relayConn struct {
	c    net.Conn
	in   *byteQueue // caller -> service
	down *window    // what the service may still send to the caller
}

// RunExecRelay is the node side of DialViaExec: it reads frames from in, keeps
// one connection per id to a loopback port or a Unix socket, and writes the service's data to out. It
// returns when in closes.
func RunExecRelay(in io.Reader, out io.Writer) error {
	var wmu sync.Mutex
	send := func(f frame) {
		wmu.Lock()
		defer wmu.Unlock()
		_ = writeFrame(out, f)
	}
	var mu sync.Mutex
	conns := map[string]*relayConn{}
	lookup := func(id string) *relayConn {
		mu.Lock()
		defer mu.Unlock()
		return conns[id]
	}

	send(frame{op: "R"})
	r := bufio.NewReaderSize(in, 64<<10)
	for {
		f, err := readFrame(r)
		if err != nil {
			break
		}
		if f.op == "P" {
			send(frame{op: "P"})
			continue
		}
		id := f.id
		if id == "" {
			continue
		}
		switch f.op {
		case "O", "U":
			nc, err := dialOnNode(f)
			if err != nil {
				send(frame{op: "C", id: id})
				continue
			}
			rc := &relayConn{c: nc, in: newByteQueue(), down: newWindow()}
			mu.Lock()
			conns[id] = rc
			mu.Unlock()
			send(frame{op: "A", id: id})
			go rc.writeLoop(id, send)
			go func() {
				copyIn(id, rc.down, nc.Read, send)
				send(frame{op: "C", id: id})
				mu.Lock()
				if conns[id] == rc {
					delete(conns, id)
				}
				mu.Unlock()
				rc.in.close()
				nc.Close() //nolint:errcheck
			}()
		case "D":
			if rc := lookup(id); rc != nil {
				rc.in.put(f.data)
			}
		case "W":
			if rc := lookup(id); rc != nil {
				rc.down.grant(f.arg)
			}
		case "C":
			// The connection stays listed, since the service may still send.
			if rc := lookup(id); rc != nil {
				rc.in.close()
			}
		}
	}

	mu.Lock()
	open := conns
	conns = map[string]*relayConn{}
	mu.Unlock()
	for _, rc := range open {
		rc.in.close()
		rc.down.close()
		rc.c.Close() //nolint:errcheck
	}
	return nil
}

// dialOnNode opens the target of f: the loopback port of an "O" frame, or the Unix socket of a "U" frame.
func dialOnNode(f frame) (net.Conn, error) {
	const timeout = 10 * time.Second
	if f.op == "O" {
		return net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", f.arg), timeout)
	}
	path, err := url.PathUnescape(f.arg)
	if err != nil {
		return nil, err
	}
	return net.DialTimeout("unix", path, timeout)
}

// writeLoop copies the caller's data to the service, then half-closes so the
// service sees the caller's end of the stream.
func (rc *relayConn) writeLoop(id string, send func(frame)) {
	copyOut(id, rc.in, rc.c.Write, send)
	if hc, ok := rc.c.(interface{ CloseWrite() error }); ok {
		hc.CloseWrite() //nolint:errcheck
	}
}
