package server

import (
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
		if err := helper.AppendEvent(id, helper.StateEvent{Type: "ready", Node: "127.0.0.1", Port: port, GateToken: tok}); err != nil {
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
