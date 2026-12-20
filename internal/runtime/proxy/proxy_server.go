package proxy

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/condatainer/condatainer/internal/utils"
)

var brPool = sync.Pool{
	New: func() any { return bufio.NewReader(nil) },
}

type closeWriter interface{ CloseWrite() error }

// loginUser is the user name of the proxy's login. The token is its password.
const loginUser = "condatainer"

// loginLimit is how long a connection gets to send its login, a variable so a test can shorten it.
var loginLimit = 10 * time.Second

// ErrNoToken is a proxy started without a token. It would take any caller.
var ErrNoToken = errors.New("proxy has no token")

// loginOK reports whether user and password are the proxy's login.
func loginOK(token, user, password string) bool {
	u := subtle.ConstantTimeCompare([]byte(user), []byte(loginUser))
	p := subtle.ConstantTimeCompare([]byte(password), []byte(token))
	return u&p == 1
}

// dialLimit is how long the proxy waits for its onward connection, a variable so a test can shorten it.
var dialLimit = utils.DefaultConnectTimeout

// dialFor opens the onward connection to target for the client on conn.
//   - It gives up after dialLimit, and when the client closes first.
//   - The client sends nothing until it is answered, so a read that ends means it left.
func dialFor(ctx context.Context, conn net.Conn, br *bufio.Reader, dial DialFunc, target string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, dialLimit)
	defer cancel()
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		if _, err := br.Peek(1); err != nil {
			cancel()
		}
	}()
	upstream, err := dial(ctx, "tcp", target)
	conn.SetReadDeadline(time.Now()) //nolint:errcheck — ends the watcher's read
	<-watched
	conn.SetReadDeadline(time.Time{}) //nolint:errcheck
	return upstream, err
}

// DialFunc dials a network connection to addr. Compatible with
// net.Dialer.DialContext and http.Transport.DialContext.
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// RunProxy listens on listenAddr and serves both SOCKS5 and HTTP,
// forwarding connections through dial. Stops when ctx is cancelled.
//   - A caller must log in as loginUser with token. A connection that has not sent its login after loginLimit is closed.
func RunProxy(ctx context.Context, listenAddr string, dial DialFunc, token string) error {
	if token == "" {
		return ErrNoToken
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("proxy listen on %s: %w", listenAddr, err)
	}
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-ctx.Done():
				return nil
			default:
				return err
			}
		}
		go serveConn(ctx, conn, dial, token)
	}
}

// serveConn peeks the first byte to distinguish SOCKS5 (0x05) from HTTP.
func serveConn(ctx context.Context, conn net.Conn, dial DialFunc, token string) {
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(loginLimit)) //nolint:errcheck — cleared once the caller has logged in
	br := brPool.Get().(*bufio.Reader)
	br.Reset(conn)
	defer func() { br.Reset(nil); brPool.Put(br) }()
	b, err := br.Peek(1)
	if err != nil {
		return
	}
	if b[0] == 0x05 {
		handleSOCKS5(ctx, br, conn, dial, token)
	} else {
		handleHTTP(ctx, br, conn, dial, token)
	}
}

// handleSOCKS5 implements RFC 1928 SOCKS5 with the user name and password method of RFC 1929, then the CONNECT command.
func handleSOCKS5(ctx context.Context, br *bufio.Reader, conn net.Conn, dial DialFunc, token string) {
	// Greeting: {ver=5, nMethods, methods...} → reply {5, 2} (user name and password), or {5, 0xFF} when it is not offered
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(br, hdr); err != nil || hdr[0] != 0x05 {
		return
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(br, methods); err != nil {
		return
	}
	if !slices.Contains(methods, 0x02) {
		conn.Write([]byte{0x05, 0xFF}) //nolint:errcheck
		return
	}
	conn.Write([]byte{0x05, 0x02}) //nolint:errcheck
	if !socks5Login(br, conn, token) {
		return
	}
	conn.SetReadDeadline(time.Time{}) //nolint:errcheck

	// Request: {ver, cmd=1, rsv, atyp, addr..., port(2)}
	req := make([]byte, 4)
	if _, err := io.ReadFull(br, req); err != nil || req[0] != 0x05 || req[1] != 0x01 {
		conn.Write([]byte{0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0}) //nolint:errcheck
		return
	}

	var host string
	switch req[3] {
	case 0x01: // IPv4
		addr := make([]byte, 4)
		if _, err := io.ReadFull(br, addr); err != nil {
			return
		}
		host = net.IP(addr).String()
	case 0x03: // domain
		lenB := make([]byte, 1)
		if _, err := io.ReadFull(br, lenB); err != nil {
			return
		}
		name := make([]byte, lenB[0])
		if _, err := io.ReadFull(br, name); err != nil {
			return
		}
		host = string(name)
	case 0x04: // IPv6
		addr := make([]byte, 16)
		if _, err := io.ReadFull(br, addr); err != nil {
			return
		}
		host = "[" + net.IP(addr).String() + "]"
	default:
		conn.Write([]byte{0x05, 0x08, 0x00, 0x01, 0, 0, 0, 0, 0, 0}) //nolint:errcheck
		return
	}

	portB := make([]byte, 2)
	if _, err := io.ReadFull(br, portB); err != nil {
		return
	}
	target := fmt.Sprintf("%s:%d", host, int(portB[0])<<8|int(portB[1]))

	upstream, err := dialFor(ctx, conn, br, dial, target)
	if err != nil {
		conn.Write([]byte{0x05, 0x04, 0x00, 0x01, 0, 0, 0, 0, 0, 0}) //nolint:errcheck
		return
	}
	defer upstream.Close()

	conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0}) //nolint:errcheck
	relay(conn, upstream)
}

// socks5Login reads the user name and password of RFC 1929 and answers it. It reports whether the login was right.
func socks5Login(br *bufio.Reader, conn net.Conn, token string) bool {
	field := func() (string, bool) {
		n, err := br.ReadByte()
		if err != nil {
			return "", false
		}
		b := make([]byte, n)
		_, err = io.ReadFull(br, b)
		return string(b), err == nil
	}
	if v, err := br.ReadByte(); err != nil || v != 0x01 {
		return false
	}
	user, ok := field()
	if !ok {
		return false
	}
	password, ok := field()
	if !ok {
		return false
	}
	if !loginOK(token, user, password) {
		conn.Write([]byte{0x01, 0x01}) //nolint:errcheck
		return false
	}
	conn.Write([]byte{0x01, 0x00}) //nolint:errcheck
	return true
}

// proxyLogin is the user name and password of a request's Basic Proxy-Authorization.
func proxyLogin(req *http.Request) (user, password string, ok bool) {
	scheme, credentials, found := strings.Cut(req.Header.Get("Proxy-Authorization"), " ")
	if !found || !strings.EqualFold(scheme, "Basic") {
		return "", "", false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(credentials))
	if err != nil {
		return "", "", false
	}
	return strings.Cut(string(raw), ":")
}

// handleHTTP serves one HTTP proxy request: a CONNECT tunnel, or a plain request with an absolute address.
//   - A request without the login is answered 407 and the connection closes.
func handleHTTP(ctx context.Context, br *bufio.Reader, conn net.Conn, dial DialFunc, token string) {
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	if user, password, ok := proxyLogin(req); !ok || !loginOK(token, user, password) {
		fmt.Fprintf(conn, "HTTP/1.1 407 Proxy Authentication Required\r\nProxy-Authenticate: Basic realm=%q\r\nConnection: close\r\nContent-Length: 0\r\n\r\n", loginUser) //nolint:errcheck
		return
	}
	conn.SetReadDeadline(time.Time{}) //nolint:errcheck
	if req.Method != http.MethodConnect {
		forwardHTTP(ctx, req, br, conn, dial)
		return
	}

	upstream, err := dialFor(ctx, conn, br, dial, req.Host)
	if err != nil {
		fmt.Fprintf(conn, "HTTP/1.1 502 Bad Gateway\r\n\r\n") //nolint:errcheck
		return
	}
	defer upstream.Close()

	fmt.Fprintf(conn, "HTTP/1.1 200 Connection Established\r\n\r\n") //nolint:errcheck
	relay(conn, upstream)
}

// forwardHTTP sends a plain `http://` request to its host and copies the answer back.
//   - The request goes on in its short form with Connection: close, so the answer ends when the host closes. The answer is copied unread, whatever its body.
//   - Only http:// addresses are forwarded. Anything else is a bad request.
//   - Expect and the proxy's own headers are dropped, since the proxy holds the body itself.
func forwardHTTP(ctx context.Context, req *http.Request, br *bufio.Reader, conn net.Conn, dial DialFunc) {
	if !req.URL.IsAbs() || req.URL.Scheme != "http" || req.URL.Host == "" {
		fmt.Fprintf(conn, "HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n") //nolint:errcheck
		return
	}
	target := req.URL.Host
	if _, _, err := net.SplitHostPort(target); err != nil {
		target = net.JoinHostPort(req.URL.Hostname(), "80")
	}
	upstream, err := dialFor(ctx, conn, br, dial, target)
	if err != nil {
		fmt.Fprintf(conn, "HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\n\r\n") //nolint:errcheck
		return
	}
	defer upstream.Close()

	req.Close = true
	if _, ok := req.Header["User-Agent"]; !ok {
		req.Header.Set("User-Agent", "") // an empty one is left out, and Write adds its own only when none is set
	}
	for _, h := range []string{"Proxy-Connection", "Proxy-Authorization", "Expect"} {
		req.Header.Del(h)
	}
	if err := req.Write(upstream); err != nil {
		fmt.Fprintf(conn, "HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\n\r\n") //nolint:errcheck
		return
	}
	io.Copy(conn, upstream) //nolint:errcheck
}

func relay(a, b net.Conn) {
	done := make(chan struct{}, 2)
	go func() {
		io.Copy(b, a) //nolint:errcheck
		if cw, ok := b.(closeWriter); ok {
			cw.CloseWrite() //nolint:errcheck
		}
		done <- struct{}{}
	}()
	go func() {
		io.Copy(a, b) //nolint:errcheck
		if cw, ok := a.(closeWriter); ok {
			cw.CloseWrite() //nolint:errcheck
		}
		done <- struct{}{}
	}()
	<-done
	<-done
}
