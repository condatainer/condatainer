package server

import (
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/helper"
)

// openGated opens the proxy of a run whose app sits behind a gate, and returns the headers the app receives.
func openGated(t *testing.T, a *authServer, id, mode string) chan http.Header {
	t.Helper()
	const token = "gate-secret"
	seen := make(chan http.Header, 4)
	socket := filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	app := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen <- r.Header.Clone() })}
	go app.Serve(ln)                  //nolint:errcheck
	t.Cleanup(func() { app.Close() }) //nolint:errcheck
	gate := httptest.NewServer(helper.NewGate(socket, token))
	t.Cleanup(gate.Close)

	if err := os.MkdirAll(helper.StateDir(id), 0o700); err != nil {
		t.Fatal(err)
	}
	port := gate.Listener.Addr().(*net.TCPAddr).Port
	// The first ready event is from before the job started again.
	for _, tok := range []string{"old", token} {
		if err := helper.AppendEvent(id, helper.StateEvent{Type: "ready", Node: "127.0.0.1", Port: port, GateToken: tok, GatePort: port}); err != nil {
			t.Fatal(err)
		}
	}
	a.s.proxies.Open(id, "code", mode, "127.0.0.1", port, "", "", time.Time{})
	return seen
}

// A link a command prints carries only the dashboard's token, and opens a helper behind a gate.
func TestAPrintedLinkOpensAGatedHelper(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	for mode, link := range map[string]struct{ host, path string }{
		helper.URLModeStrip:     {"localhost:" + strconv.Itoa(testPort), "/h/ide-strip/"},
		helper.URLModeBase:      {"localhost:" + strconv.Itoa(testPort), "/h/ide-base/"},
		helper.URLModeSubdomain: {"ide-subdomain.localhost:" + strconv.Itoa(testPort), "/"},
	} {
		t.Run(mode, func(t *testing.T) {
			a := newAuthServer(t)
			seen := openGated(t, a, "ide-"+mode, mode)

			first := a.do(link.host, link.path+"?cnt_token="+a.token)
			cookies := first.Result().Cookies()
			if first.Code != http.StatusFound || len(cookies) != 1 {
				t.Fatalf("the link: status %d, %d cookies", first.Code, len(cookies))
			}
			page := a.do(link.host, link.path, cookies[0])
			if page.Code != http.StatusOK {
				t.Fatalf("the page: %d %s", page.Code, page.Body)
			}
			if h := <-seen; h.Get(helper.GateHeader) != "" || strings.Contains(h.Get("Cookie"), a.token) {
				t.Errorf("the app received a token: %v", h)
			}
			if got := a.do(link.host, link.path); got.Code != http.StatusUnauthorized {
				t.Errorf("without a sign-in: status %d, want 401", got.Code)
			}
		})
	}
}

func TestAHelperWithNoGateGetsNoGateHeader(t *testing.T) {
	a := newAuthServer(t)
	req := httptest.NewRequest("GET", "http://localhost:44449/h/lab-20260101-000000/x", nil)
	req.AddCookie(a.cookie())
	req.Header.Set(helper.GateHeader, "from-the-browser")
	a.h.ServeHTTP(httptest.NewRecorder(), req)
	if got := (<-a.seen).Header.Get(helper.GateHeader); got != "" {
		t.Errorf("the helper received %s %q", helper.GateHeader, got)
	}
}

// openSocketRun opens the proxy of a run whose ready event names socket and whose gate has no port open.
// port is the one the run was given.
func openSocketRun(t *testing.T, a *authServer, id, socket string, port int) {
	t.Helper()
	if err := os.MkdirAll(helper.StateDir(id), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := helper.PrepareGateRequest(id); err != nil {
		t.Fatal(err)
	}
	ev := helper.StateEvent{Type: "ready", Node: "127.0.0.1", Port: port, GateToken: "gate-secret", Socket: socket}
	if err := helper.AppendEvent(id, ev); err != nil {
		t.Fatal(err)
	}
	a.s.proxies.Open(id, "code", helper.URLModeStrip, "127.0.0.1", port, "", "", time.Time{})
	t.Cleanup(func() { a.s.proxies.Close(id) })
}

func TestAnAppIsReachedAtItsSocketWithNoPortAndNoToken(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	a := newAuthServer(t)
	socket := filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan http.Header, 1)
	app := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead { // the proxy's first request
			seen <- r.Header.Clone()
		}
	})}
	go app.Serve(ln)  //nolint:errcheck
	defer app.Close() //nolint:errcheck

	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := closed.Addr().(*net.TCPAddr).Port
	closed.Close()

	openSocketRun(t, a, "ide-socket", socket, port)
	page := a.do("localhost:"+strconv.Itoa(testPort), "/h/ide-socket/", a.cookie())
	if page.Code != http.StatusOK {
		t.Fatalf("the page: %d %s", page.Code, page.Body)
	}
	if h := <-seen; h.Get(helper.GateHeader) != "" {
		t.Errorf("the app received the gate's token: %v", h)
	}
	if helper.GatePortRequested("ide-socket") {
		t.Error("the gate was asked for a port")
	}
}

func TestTheGateIsAskedForAPortWhenTheSocketDoesNotAnswer(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	a := newAuthServer(t)
	token := make(chan string, 1)
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { token <- r.Header.Get(helper.GateHeader) }))
	defer gate.Close()

	// The gate answers on a port other than the run's, as when that one was taken.
	go func() {
		for !helper.GatePortRequested("ide-port") {
			time.Sleep(10 * time.Millisecond)
		}
		helper.AppendEvent("ide-port", helper.StateEvent{Type: "gate", GatePort: gate.Listener.Addr().(*net.TCPAddr).Port}) //nolint:errcheck
	}()
	openSocketRun(t, a, "ide-port", filepath.Join(t.TempDir(), "missing"), 1)
	page := a.do("localhost:"+strconv.Itoa(testPort), "/h/ide-port/", a.cookie())
	if page.Code != http.StatusOK {
		t.Fatalf("the page: %d %s", page.Code, page.Body)
	}
	if got := <-token; got != "gate-secret" {
		t.Errorf("the gate received token %q", got)
	}
}

func TestAGateThatOpensNoPortIsAnError(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	old := gatePortTimeout
	gatePortTimeout = 50 * time.Millisecond
	defer func() { gatePortTimeout = old }()
	a := newAuthServer(t)
	openSocketRun(t, a, "ide-none", filepath.Join(t.TempDir(), "missing"), 1)
	if a.s.proxies.Get("ide-none") != nil || a.s.proxies.LastError("ide-none") != helper.ErrGatePortClosed.Error() {
		t.Errorf("last error = %q", a.s.proxies.LastError("ide-none"))
	}
}

// System ssh accepts a connection and closes it when the node's side does not answer.
func TestASocketThatClosesWithNoAnswerIsNotUsed(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	r := newAuthServer(t).s.proxies
	if r.dialSocket("ide", helper.Gate{Socket: socket}, (&net.Dialer{}).DialContext) != nil {
		t.Error("the socket is used")
	}
}

// A helper that ends while its proxy is being opened is not opened, then or later.
func TestAHelperThatEndsWhileItIsOpenedStaysClosed(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	const id = "ide-1"
	if err := os.MkdirAll(helper.StateDir(id), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := helper.PrepareGateRequest(id); err != nil {
		t.Fatal(err)
	}
	if err := helper.AppendEvent(id, helper.StateEvent{Type: "ready", Node: "127.0.0.1", Port: 9, GateToken: "t"}); err != nil {
		t.Fatal(err)
	}
	r := newProxyRegistry(slog.New(slog.DiscardHandler))
	open := func() { r.Open(id, "ide", helper.URLModeStrip, "127.0.0.1", 9, "", "", time.Time{}) }
	opened := make(chan struct{})
	go func() { open(); close(opened) }()
	for !helper.GatePortRequested(id) {
		time.Sleep(5 * time.Millisecond)
	}
	r.End(id)
	if err := helper.AppendEvent(id, helper.StateEvent{Type: "gate", GatePort: 9}); err != nil {
		t.Fatal(err)
	}
	<-opened
	if r.Get(id) != nil {
		t.Error("the helper is open after it ended")
	}
	open()
	if r.Get(id) != nil {
		t.Error("the helper was opened again")
	}
}
