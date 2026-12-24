package helper

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"path/filepath"
	"time"

	"github.com/condatainer/condatainer/internal/utils"
)

const (
	// GateHeader is the request header that carries a gate's token.
	GateHeader = "X-Cnt-Gate"
	// maxSocketPath is the longest path a Unix socket address holds.
	maxSocketPath = 107
	// gateAskInterval is how often the events are read for the port a gate was asked for.
	gateAskInterval = 300 * time.Millisecond
)

// ErrSocketPathTooLong is a socket path that does not fit in a Unix socket address.
var ErrSocketPathTooLong = errors.New("socket path is longer than 107 bytes")

// ErrGatePortClosed is a gate that was asked for a port and did not open one in time.
var ErrGatePortClosed = errors.New("the helper's gate did not open its port")

const gateRefused = "Open this helper from the CondaTainer dashboard.\n" +
	"If you did, the dashboard is older than the helper. Run `condatainer server restart` on the login node.\n"

// NewGateToken returns a random token for a gate.
func NewGateToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Gate says how to reach an app behind a gate. A run with no gate has the zero value.
type Gate struct {
	Socket string // the app's own socket on the node, which asks for no token
	Token  string // what the gate asks for on Port
	Port   int    // the port the gate listens on, or 0 while it is closed
}

// ReadGate returns the gate a run is behind.
// The newest ready event decides, since a job that starts again makes a new token and socket.
func ReadGate(id string) (Gate, error) {
	events, _, err := ReadEventsFrom(id, 0)
	if err != nil {
		return Gate{}, err
	}
	var gate Gate
	for _, ev := range events {
		switch ev.Type {
		case "ready":
			gate = Gate{Socket: ev.Socket, Token: ev.GateToken, Port: ev.GatePort}
		case "gate":
			gate.Port = ev.GatePort
		}
	}
	return gate, nil
}

// gateRequestPath is the file in a run's state folder that asks its gate for a port. It is empty until someone asks.
func gateRequestPath(id string) string { return filepath.Join(StateDir(id), "gate-request") }

// PrepareGateRequest makes the empty request file of a run, before its gate reports ready.
// The file exists from the start because a network filesystem may go on reporting a new file as missing.
func PrepareGateRequest(id string) error {
	return os.WriteFile(gateRequestPath(id), nil, utils.PermPrivate)
}

// GatePortRequested reports whether someone asked the gate of a run for a port.
func GatePortRequested(id string) bool {
	data, err := os.ReadFile(gateRequestPath(id))
	return err == nil && len(data) > 0
}

// OpenGatePort asks the gate of a run to listen on a port, and returns the port once the gate reports it.
// A gate that already listens is not asked again. It returns ErrGatePortClosed when ctx ends first.
func OpenGatePort(ctx context.Context, id string) (int, error) {
	asked := false
	for {
		gate, err := ReadGate(id)
		if err != nil {
			return 0, err
		}
		if gate.Port != 0 {
			return gate.Port, nil
		}
		if !asked {
			f, err := os.OpenFile(gateRequestPath(id), os.O_WRONLY, 0)
			if err != nil {
				return 0, err
			}
			_, err = f.WriteString("port\n")
			if err := errors.Join(err, f.Close()); err != nil {
				return 0, err
			}
			asked = true
		}
		select {
		case <-ctx.Done():
			return 0, ErrGatePortClosed
		case <-time.After(gateAskInterval):
		}
	}
}

// CheckSocketPath refuses a socket path that is too long to connect to.
func CheckSocketPath(path string) error {
	if len(path) > maxSocketPath {
		return fmt.Errorf("%w: %s", ErrSocketPathTooLong, path)
	}
	return nil
}

// NewGate returns a handler that passes each request carrying token in GateHeader to the app listening on socket.
//   - Any other request gets 401 and never reaches the app.
//   - The app sees the request as it came, without GateHeader. Its Host, Origin and X-Forwarded headers are unchanged.
//   - WebSocket upgrades pass, and a response is flushed as it is written.
func NewGate(socket, token string) http.Handler {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = "app" // unused: the transport always dials the socket
			pr.Out.URL.RawQuery = pr.In.URL.RawQuery
			pr.Out.Host = pr.In.Host
			// ReverseProxy drops these before Rewrite.
			for _, name := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
				if values := pr.In.Header.Values(name); len(values) > 0 {
					pr.Out.Header[name] = values
				}
			}
			pr.Out.Header.Del(GateHeader)
		},
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
			DisableCompression:  true,
			MaxIdleConnsPerHost: 32,
		},
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				return // the browser left
			}
			http.Error(w, "the app does not answer: "+err.Error(), http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get(GateHeader)), []byte(token)) != 1 {
			http.Error(w, gateRefused, http.StatusUnauthorized)
			return
		}
		proxy.ServeHTTP(w, r)
	})
}
