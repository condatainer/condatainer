package proxy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// shortDialLimit shortens how long the proxy waits for its onward connection.
func shortDialLimit(t *testing.T, d time.Duration) {
	t.Helper()
	old := dialLimit
	dialLimit = d
	t.Cleanup(func() { dialLimit = old })
}

// hangingDial never connects, and ends when its context does.
func hangingDial(ended chan<- error) DialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		<-ctx.Done()
		if ended != nil {
			ended <- ctx.Err()
		}
		return nil, ctx.Err()
	}
}

// serve runs the proxy's side of a connection and returns the client's side.
func serve(t *testing.T, dial DialFunc) net.Conn {
	t.Helper()
	client, server := net.Pipe()
	go serveConn(context.Background(), server, dial)
	t.Cleanup(func() { client.Close() })
	return client
}

const connectRequest = "CONNECT far.example:443 HTTP/1.1\r\nHost: far.example:443\r\n\r\n"

func TestHTTPConnectAnswers502WhenTheDialPassesTheLimit(t *testing.T) {
	shortDialLimit(t, 100*time.Millisecond)
	client := serve(t, hangingDial(nil))
	go client.Write([]byte(connectRequest)) //nolint:errcheck
	client.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(client).ReadString('\n')
	if err != nil || !strings.Contains(line, "502") {
		t.Fatalf("answer = %q, %v; want a 502", line, err)
	}
}

func TestSOCKS5AnswersAFailureWhenTheDialPassesTheLimit(t *testing.T) {
	shortDialLimit(t, 100*time.Millisecond)
	client := serve(t, hangingDial(nil))
	client.SetDeadline(time.Now().Add(5 * time.Second))
	go func() {
		client.Write([]byte{0x05, 0x01, 0x00}) //nolint:errcheck
		io.ReadFull(client, make([]byte, 2))   //nolint:errcheck
	}()
	// The greeting's answer is read above, so the request follows it.
	time.Sleep(50 * time.Millisecond)
	req := append([]byte{0x05, 0x01, 0x00, 0x03, byte(len("far.example"))}, "far.example"...)
	req = append(req, 0x01, 0xbb)
	go client.Write(req) //nolint:errcheck
	reply := make([]byte, 10)
	if _, err := io.ReadFull(client, reply); err != nil || reply[1] != 0x04 {
		t.Fatalf("reply = %v, %v; want the host-unreachable code 4", reply, err)
	}
}

func TestADialEndsWhenItsClientCloses(t *testing.T) {
	shortDialLimit(t, time.Minute)
	ended := make(chan error, 1)
	client := serve(t, hangingDial(ended))
	go client.Write([]byte(connectRequest)) //nolint:errcheck
	time.Sleep(100 * time.Millisecond)
	client.Close()
	select {
	case err := <-ended:
		if err == nil {
			t.Error("the dial ended without an error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the dial kept waiting after its client closed")
	}
}

func TestADialThatConnectsStillRelays(t *testing.T) {
	shortDialLimit(t, time.Minute)
	far, farEnd := net.Pipe()
	go func() {
		defer farEnd.Close()
		io.Copy(farEnd, farEnd) //nolint:errcheck — echoes
	}()
	client := serve(t, func(ctx context.Context, network, addr string) (net.Conn, error) { return far, nil })
	client.SetDeadline(time.Now().Add(5 * time.Second))
	go client.Write([]byte(connectRequest)) //nolint:errcheck
	br := bufio.NewReader(client)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("reading the answer: %v", err)
		}
		if line == "\r\n" {
			break
		}
	}
	go client.Write([]byte("hello")) //nolint:errcheck
	got := make([]byte, 5)
	if _, err := io.ReadFull(br, got); err != nil || string(got) != "hello" {
		t.Fatalf("echo = %q, %v; want hello", got, err)
	}
}

// origin is a server of plain HTTP that records what it was asked.
type origin struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []*http.Request
	body []string
}

func newOrigin(t *testing.T) *origin {
	t.Helper()
	o := &origin{}
	o.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		o.mu.Lock()
		o.reqs = append(o.reqs, r)
		o.body = append(o.body, string(b))
		o.mu.Unlock()
		w.Header().Set("X-Origin", "yes")
		fmt.Fprint(w, "from the origin")
	}))
	t.Cleanup(o.Close)
	return o
}

// dialTo connects every address to the server at addr.
func dialTo(addr string) DialFunc {
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
}

// A Go client sends an http:// address to its proxy as a plain request, and the proxy forwards it.
func TestPlainHTTPRequestIsForwardedToItsHost(t *testing.T) {
	o := newOrigin(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serveConn(context.Background(), c, dialTo(o.Listener.Addr().String()))
		}
	}()
	proxyURL, _ := url.Parse("http://" + ln.Addr().String())
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}, Timeout: 5 * time.Second}

	resp, err := client.Get("http://far.example/data/file.txt?x=1")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "from the origin" || resp.Header.Get("X-Origin") != "yes" {
		t.Errorf("answer = %q, header %v; want the origin's", body, resp.Header)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.reqs) != 1 {
		t.Fatalf("the origin saw %d requests, want 1", len(o.reqs))
	}
	got := o.reqs[0]
	if got.RequestURI != "/data/file.txt?x=1" || got.Host != "far.example" || !got.Close {
		t.Errorf("origin saw %q for host %q, close %v; want the short form for far.example, closing", got.RequestURI, got.Host, got.Close)
	}
}

func TestPlainHTTPRequestKeepsItsBodyAndDropsTheProxysHeaders(t *testing.T) {
	o := newOrigin(t)
	client := serve(t, dialTo(o.Listener.Addr().String()))
	client.SetDeadline(time.Now().Add(5 * time.Second))
	go client.Write([]byte("POST http://far.example/up HTTP/1.1\r\nHost: far.example\r\nContent-Length: 5\r\nProxy-Authorization: Basic eDp5\r\nProxy-Connection: keep-alive\r\n\r\nhello")) //nolint:errcheck
	resp, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body) //nolint:errcheck
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.reqs) != 1 || o.body[0] != "hello" {
		t.Fatalf("origin saw %d requests with bodies %q, want one with hello", len(o.reqs), o.body)
	}
	if h := o.reqs[0].Header; h.Get("Proxy-Authorization") != "" || h.Get("Proxy-Connection") != "" {
		t.Errorf("the proxy's headers reached the origin: %v", h)
	}
}

func TestPlainHTTPRequestThatCannotBeForwarded(t *testing.T) {
	shortDialLimit(t, 100*time.Millisecond)
	for name, tc := range map[string]struct{ request, want string }{
		"not an absolute address": {"GET /file HTTP/1.1\r\nHost: far.example\r\n\r\n", "400"},
		"an https address":        {"GET https://far.example/ HTTP/1.1\r\nHost: far.example\r\n\r\n", "400"},
		"a host that never opens": {"GET http://far.example/ HTTP/1.1\r\nHost: far.example\r\n\r\n", "502"},
	} {
		t.Run(name, func(t *testing.T) {
			client := serve(t, hangingDial(nil))
			client.SetDeadline(time.Now().Add(5 * time.Second))
			go client.Write([]byte(tc.request)) //nolint:errcheck
			line, err := bufio.NewReader(client).ReadString('\n')
			if err != nil || !strings.Contains(line, tc.want) {
				t.Errorf("answer = %q, %v; want %s", line, err, tc.want)
			}
		})
	}
}
