package proxy

import (
	"context"
	"log/slog"
	"net"
	"sync"
	"time"
)

// reconnectTries is how many times in a row a lost tunnel is opened again before the proxy ends.
const reconnectTries = 5

// The wait before the first try to reconnect, and the longest wait between tries. They are variables so tests can shorten them.
var (
	reconnectFirst = 5 * time.Second
	reconnectMax   = time.Minute
)

// link is the tunnel of a running proxy, replaced by a new one each time it is lost.
type link struct {
	open func() (*Tunnel, error)
	lost func(why error) // called when the tunnel ends on its own
	back func()          // called when a new tunnel is open

	mu     sync.Mutex
	tunnel *Tunnel       // nil while there is none
	up     chan struct{} // closed when tunnel is set
}

func newLink(t *Tunnel, open func() (*Tunnel, error), lost func(error), back func()) *link {
	up := make(chan struct{})
	close(up)
	return &link{open: open, lost: lost, back: back, tunnel: t, up: up}
}

// Dial connects through the tunnel. With none open it waits for one until ctx ends.
func (l *link) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	for {
		l.mu.Lock()
		t, up := l.tunnel, l.up
		l.mu.Unlock()
		if t != nil {
			return t.Dial(ctx, network, addr)
		}
		select {
		case <-up:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// keep opens a new tunnel each time the current one ends. It returns nil when ctx is cancelled, and stops the tunnel then.
//   - After reconnectTries tries it gives up, and returns why the last one failed.
//   - Only a tunnel that lasts reconnectMax starts the count again, so a host that accepts and drops is not asked in a loop.
func (l *link) keep(ctx context.Context) error {
	tries := 0
	t := l.tunnel
	for {
		opened := time.Now()
		select {
		case <-ctx.Done():
		case <-t.Done:
		}
		t.Stop()
		if ctx.Err() != nil {
			return nil
		}
		l.mu.Lock()
		l.tunnel, l.up = nil, make(chan struct{})
		l.mu.Unlock()
		if time.Since(opened) >= reconnectMax {
			tries = 0
		}
		err := t.Why()
		l.lost(err)
		if t, err = l.reopen(ctx, &tries, err); t == nil {
			return err
		}
		l.mu.Lock()
		l.tunnel = t
		close(l.up)
		l.mu.Unlock()
		l.back()
	}
}

// reopen tries until a tunnel opens. It returns no tunnel when ctx is cancelled, and last with none when no try is left.
// The wait before each try doubles, up to reconnectMax.
func (l *link) reopen(ctx context.Context, tries *int, last error) (*Tunnel, error) {
	for *tries < reconnectTries {
		select {
		case <-ctx.Done():
			return nil, nil
		case <-time.After(min(reconnectFirst<<*tries, reconnectMax)):
		}
		*tries++
		t, err := l.open()
		if ctx.Err() != nil {
			if err == nil {
				t.Stop()
			}
			return nil, nil
		}
		if err == nil {
			return t, nil
		}
		slog.Default().Debug("proxy tunnel not reopened", "try", *tries, "err", err)
		last = err
	}
	return nil, last
}
