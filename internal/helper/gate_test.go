package helper

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// startGate serves app on a socket and returns the address of a gate in front of it.
func startGate(t *testing.T, token string, app http.HandlerFunc) string {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	backend := &http.Server{Handler: app}
	go backend.Serve(ln)                  //nolint:errcheck
	t.Cleanup(func() { backend.Close() }) //nolint:errcheck
	gate := httptest.NewServer(NewGate(socket, token))
	t.Cleanup(gate.Close)
	return gate.Listener.Addr().String()
}

func TestGateAsksForTheToken(t *testing.T) {
	reached := 0
	addr := startGate(t, "secret", func(w http.ResponseWriter, r *http.Request) { reached++ })
	for token, want := range map[string]int{"": 401, "wrong": 401, "secret": 200} {
		req, _ := http.NewRequest("GET", "http://"+addr+"/", nil)
		if token != "" {
			req.Header.Set(GateHeader, token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("token %q: status %d, want %d", token, resp.StatusCode, want)
		}
	}
	if reached != 1 {
		t.Errorf("the app saw %d requests, want 1", reached)
	}
}

func TestGatePassesTheRequestUnchanged(t *testing.T) {
	var got *http.Request
	addr := startGate(t, "secret", func(w http.ResponseWriter, r *http.Request) { got = r })
	req, _ := http.NewRequest("GET", "http://"+addr+"/h/a%2Fb/?folder=/x;y&z", nil)
	req.Host = "127.0.0.1:9100"
	headers := map[string]string{
		"Origin":            "http://127.0.0.1:9100",
		"X-Forwarded-Host":  "localhost:4321",
		"X-Forwarded-Proto": "https",
		"X-Forwarded-For":   "10.0.0.1",
		"Cookie":            "app=1",
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	req.Header.Set(GateHeader, "secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got == nil {
		t.Fatal("the app got no request")
	}
	if got.Host != "127.0.0.1:9100" || got.RequestURI != "/h/a%2Fb/?folder=/x;y&z" {
		t.Errorf("host %q, uri %q", got.Host, got.RequestURI)
	}
	for name, want := range headers {
		if value := got.Header.Get(name); value != want {
			t.Errorf("%s = %q, want %q", name, value, want)
		}
	}
	if _, ok := got.Header[GateHeader]; ok {
		t.Error("the app sees the gate's token")
	}
}

func TestGatePassesAWebSocket(t *testing.T) {
	addr := startGate(t, "secret", func(w http.ResponseWriter, r *http.Request) {
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		fmt.Fprint(rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		rw.Flush()
		line, _ := rw.ReadString('\n')
		fmt.Fprint(rw, "echo "+line)
		rw.Flush()
	})
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n%s: secret\r\n\r\n", GateHeader)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v, %v", resp, err)
	}
	fmt.Fprint(conn, "hi\n")
	if line, err := br.ReadString('\n'); (err != nil && err != io.EOF) || line != "echo hi\n" {
		t.Errorf("read %q, %v", line, err)
	}
}

func TestCheckSocketPath(t *testing.T) {
	if err := CheckSocketPath("/" + strings.Repeat("a", 106)); err != nil {
		t.Errorf("107 bytes: %v", err)
	}
	if err := CheckSocketPath("/" + strings.Repeat("a", 107)); !errors.Is(err, ErrSocketPathTooLong) {
		t.Errorf("108 bytes: %v, want ErrSocketPathTooLong", err)
	}
}
