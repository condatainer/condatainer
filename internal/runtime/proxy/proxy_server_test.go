package proxy

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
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

const testToken = "0123456789abcdef"

// basic is the Proxy-Authorization header of a login with the given token.
func basic(token string) string {
	return "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(loginUser+":"+token)) + "\r\n"
}

// serve runs the proxy's side of a connection and returns the client's side.
func serve(t *testing.T, dial DialFunc) net.Conn {
	t.Helper()
	client, server := net.Pipe()
	go serveConn(context.Background(), server, dial, testToken)
	t.Cleanup(func() { client.Close() })
	return client
}

// socksLogin is the greeting and the login of a SOCKS5 client, and the two answers it reads.
func socksLogin(client net.Conn, token string) (method, status byte, err error) {
	go client.Write([]byte{0x05, 0x01, 0x02}) //nolint:errcheck
	greeting := make([]byte, 2)
	if _, err = io.ReadFull(client, greeting); err != nil {
		return 0, 0, err
	}
	if greeting[1] != 0x02 {
		return greeting[1], 0, nil
	}
	login := append([]byte{0x01, byte(len(loginUser))}, loginUser...)
	login = append(login, byte(len(token)))
	go client.Write(append(login, token...)) //nolint:errcheck
	answer := make([]byte, 2)
	_, err = io.ReadFull(client, answer)
	return greeting[1], answer[1], err
}

var connectRequest = "CONNECT far.example:443 HTTP/1.1\r\nHost: far.example:443\r\n" + basic(testToken) + "\r\n"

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
	if _, status, err := socksLogin(client, testToken); err != nil || status != 0 {
		t.Fatalf("login = %d, %v", status, err)
	}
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
			go serveConn(context.Background(), c, dialTo(o.Listener.Addr().String()), testToken)
		}
	}()
	proxyURL, _ := url.Parse("http://" + loginUser + ":" + testToken + "@" + ln.Addr().String())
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
	go client.Write([]byte("POST http://far.example/up HTTP/1.1\r\nHost: far.example\r\nContent-Length: 5\r\n" + strings.TrimSuffix(basic(testToken), "\r\n") + "\r\nProxy-Connection: keep-alive\r\n\r\nhello")) //nolint:errcheck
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
		"not an absolute address": {"GET /file HTTP/1.1\r\nHost: far.example\r\n" + basic(testToken) + "\r\n", "400"},
		"an https address":        {"GET https://far.example/ HTTP/1.1\r\nHost: far.example\r\n" + basic(testToken) + "\r\n", "400"},
		"a host that never opens": {"GET http://far.example/ HTTP/1.1\r\nHost: far.example\r\n" + basic(testToken) + "\r\n", "502"},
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

// httpStatus sends a request to a proxy and returns the first line of its answer.
func httpStatus(t *testing.T, request string) string {
	t.Helper()
	client := serve(t, func(context.Context, string, string) (net.Conn, error) {
		t.Error("the proxy dialed for a caller that was not logged in")
		return nil, errors.New("no dial")
	})
	client.SetDeadline(time.Now().Add(5 * time.Second))
	go client.Write([]byte(request)) //nolint:errcheck
	line, err := bufio.NewReader(client).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return line
}

func TestHTTPWithoutTheLoginGets407(t *testing.T) {
	for name, header := range map[string]string{
		"none":           "",
		"a wrong token":  basic("wrong"),
		"another scheme": "Proxy-Authorization: Bearer " + testToken + "\r\n",
		"not base64":     "Proxy-Authorization: Basic %%%\r\n",
		"a wrong user":   "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("root:"+testToken)) + "\r\n",
	} {
		for _, request := range []string{
			"CONNECT far.example:443 HTTP/1.1\r\nHost: far.example:443\r\n" + header + "\r\n",
			"GET http://far.example/ HTTP/1.1\r\nHost: far.example\r\n" + header + "\r\n",
		} {
			if line := httpStatus(t, request); !strings.Contains(line, "407") {
				t.Errorf("%s: answer %q to %q, want a 407", name, line, strings.SplitN(request, " ", 2)[0])
			}
		}
	}
}

func TestSOCKS5WithoutTheLoginIsRefused(t *testing.T) {
	t.Run("a client that offers no login", func(t *testing.T) {
		client := serve(t, hangingDial(nil))
		client.SetDeadline(time.Now().Add(5 * time.Second))
		go client.Write([]byte{0x05, 0x01, 0x00}) //nolint:errcheck
		answer := make([]byte, 2)
		if _, err := io.ReadFull(client, answer); err != nil || answer[1] != 0xFF {
			t.Fatalf("answer = %v, %v; want the refusal 0xFF", answer, err)
		}
	})
	t.Run("a wrong token", func(t *testing.T) {
		client := serve(t, hangingDial(nil))
		client.SetDeadline(time.Now().Add(5 * time.Second))
		if _, status, err := socksLogin(client, "wrong"); err != nil || status == 0 {
			t.Fatalf("status = %d, %v; want a failure", status, err)
		}
	})
}

// A connection that never sends its login is closed, and a right login lifts the limit.
func TestAConnectionThatSendsNoLoginIsClosed(t *testing.T) {
	old := loginLimit
	loginLimit = 100 * time.Millisecond
	t.Cleanup(func() { loginLimit = old })
	client := serve(t, hangingDial(nil))
	client.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := client.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("read = %v, want the proxy to close the connection", err)
	}
}

func TestAConnectionThatLoggedInIsNotCutAtTheLoginLimit(t *testing.T) {
	old := loginLimit
	loginLimit = 200 * time.Millisecond
	t.Cleanup(func() { loginLimit = old })
	far, farEnd := net.Pipe()
	go func() {
		defer farEnd.Close()
		io.Copy(farEnd, farEnd) //nolint:errcheck
	}()
	client := serve(t, func(context.Context, string, string) (net.Conn, error) { return far, nil })
	client.SetDeadline(time.Now().Add(5 * time.Second))
	go client.Write([]byte(connectRequest)) //nolint:errcheck
	br := bufio.NewReader(client)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if line == "\r\n" {
			break
		}
	}
	time.Sleep(2 * loginLimit)
	go client.Write([]byte("hello")) //nolint:errcheck
	got := make([]byte, 5)
	if _, err := io.ReadFull(br, got); err != nil || string(got) != "hello" {
		t.Fatalf("echo = %q, %v; want hello", got, err)
	}
}

func TestProxyWithoutATokenDoesNotStart(t *testing.T) {
	if err := RunProxy(context.Background(), "127.0.0.1:0", nil, ""); !errors.Is(err, ErrNoToken) {
		t.Fatalf("RunProxy = %v, want ErrNoToken", err)
	}
}

// A Go client with the wrong login learns why from the proxy's own answer, for a tunnel and for a plain request.
func TestAClientWithTheWrongLoginSeesTheStatus(t *testing.T) {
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
			go serveConn(context.Background(), c, hangingDial(nil), testToken)
		}
	}()
	proxyURL, _ := url.Parse("http://" + loginUser + ":wrong@" + ln.Addr().String())
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}, Timeout: 5 * time.Second}
	if _, err := client.Get("https://far.example/"); err == nil || !strings.Contains(err.Error(), "Proxy Authentication Required") {
		t.Errorf("https error = %v, want the 407 text", err)
	}
	resp, err := client.Get("http://far.example/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusProxyAuthRequired {
		t.Errorf("http status = %d, want 407", resp.StatusCode)
	}
}
