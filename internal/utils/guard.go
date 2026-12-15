package utils

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptrace"
	"time"
)

// ErrConnectTimeout and ErrIdleTimeout are the causes a Guard cancels a request with.
var (
	ErrConnectTimeout = errors.New("no connection")
	ErrIdleTimeout    = errors.New("no data received")
)

// The limits a Guard takes when a caller passes 0.
const (
	DefaultConnectTimeout = 10 * time.Second
	DefaultIdleTimeout    = time.Minute
)

// Guard bounds one HTTP request with two timers. Neither limits the total time of a transfer.
//   - The connect timer runs from the request for a connection to the connection. It covers the TCP connect, the CONNECT exchange with a proxy and the TLS handshake.
//   - The idle timer runs while a body is read. It restarts at each read that gives bytes.
//   - The wait for the first byte is the transport's ResponseHeaderTimeout, not the guard's.
type Guard struct {
	ctx                context.Context
	cancel             context.CancelCauseFunc
	connect, idle      time.Duration
	connecting, idling *time.Timer
}

// NewGuard returns ctx with the guard's timers on it. A connect or idle of 0 takes its default.
func NewGuard(ctx context.Context, connect, idle time.Duration) (context.Context, *Guard) {
	if connect <= 0 {
		connect = DefaultConnectTimeout
	}
	if idle <= 0 {
		idle = DefaultIdleTimeout
	}
	ctx, cancel := context.WithCancelCause(ctx)
	g := &Guard{cancel: cancel, connect: connect, idle: idle}
	g.connecting = time.AfterFunc(connect, func() { cancel(ErrConnectTimeout) })
	g.connecting.Stop()
	g.idling = time.AfterFunc(idle, func() { cancel(ErrIdleTimeout) })
	g.idling.Stop()
	// Each redirect asks for a connection of its own.
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) { g.connecting.Reset(connect) },
		GotConn: func(httptrace.GotConnInfo) { g.connecting.Stop() },
	})
	g.ctx = ctx
	return ctx, g
}

// Body returns r with the idle timer running, restarted at each read that gives bytes.
func (g *Guard) Body(r io.Reader) io.Reader {
	g.idling.Reset(g.idle)
	return guardedBody{r: r, g: g}
}

type guardedBody struct {
	r io.Reader
	g *Guard
}

func (b guardedBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if n > 0 {
		b.g.idling.Reset(b.g.idle)
	}
	return n, err
}

// Err names the timeout that ended the request, and otherwise returns err. It drops err when it names a timeout, since a cancelled request's error carries the URL.
func (g *Guard) Err(err error) error {
	if err == nil {
		return nil
	}
	switch cause := context.Cause(g.ctx); {
	case errors.Is(cause, ErrConnectTimeout):
		return fmt.Errorf("%w within %s", ErrConnectTimeout, g.connect)
	case errors.Is(cause, ErrIdleTimeout):
		return fmt.Errorf("%w for %s", ErrIdleTimeout, g.idle)
	}
	return err
}

// Stop stops the timers and ends the request's context.
func (g *Guard) Stop() {
	g.connecting.Stop()
	g.idling.Stop()
	g.cancel(nil)
}
