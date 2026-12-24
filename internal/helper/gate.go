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
)

const (
	// GateHeader is the request header that carries a gate's token.
	GateHeader = "X-Cnt-Gate"
	// maxSocketPath is the longest path a Unix socket address holds.
	maxSocketPath = 107
)

// ErrSocketPathTooLong is a socket path that does not fit in a Unix socket address.
var ErrSocketPathTooLong = errors.New("socket path is longer than 107 bytes")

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
	Token  string // what the gate asks for on the run's port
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
		if ev.Type == "ready" {
			gate = Gate{Socket: ev.Socket, Token: ev.GateToken}
		}
	}
	return gate, nil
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
