package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/helper"
)

const pathTestID = "code-server-20260101-000000"

// seen is what a path-test backend saw of one request.
type seen struct {
	path, rawQuery, host, origin string
	header                       http.Header
}

// pathServer is a srv whose registry holds one helper run, backed by a server that records each request.
type pathServer struct {
	s       *srv
	backend *url.URL
	last    chan seen
}

func newPathServer(t *testing.T, mode string) *pathServer {
	t.Helper()
	p := &pathServer{last: make(chan seen, 4)}
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.last <- seen{r.URL.Path, r.URL.RawQuery, r.Host, r.Header.Get("Origin"), r.Header.Clone()}
		w.Header().Set("Location", "http://"+r.Host+"/login")
		w.Header().Add("Set-Cookie", "a=1; Path=/; Max-Age=34560000")
	}))
	t.Cleanup(b.Close)
	p.backend, _ = url.Parse(b.URL)
	p.s = &srv{proxies: newProxyRegistry(quietLog())}
	p.s.proxies.entries[pathTestID] = &proxyEntry{
		rp:   newEntryProxy(pathTestID, mode, p.backend, nil, func() {}),
		name: "code-server",
		mode: mode,
		end:  time.Now().Add(30 * time.Hour),
	}
	return p
}

func (p *pathServer) path(target string, hdr ...string) (*httptest.ResponseRecorder, seen) {
	req := httptest.NewRequest("GET", "http://dash"+target, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	p.s.servePathProxy(rec, req)
	select {
	case got := <-p.last:
		return rec, got
	default:
		return rec, seen{}
	}
}

func TestPathProxyForwardsByMode(t *testing.T) {
	for _, tc := range []struct{ mode, want string }{
		{helper.URLModeStrip, "/x/y"},
		{helper.URLModeBase, "/h/" + pathTestID + "/x/y"},
	} {
		p := newPathServer(t, tc.mode)
		rec, got := p.path("/h/" + pathTestID + "/x/y?a=1")
		if rec.Code != http.StatusOK || got.path != tc.want || got.rawQuery != "a=1" {
			t.Errorf("%s: backend saw %q ?%s, status %d, want %q ?a=1", tc.mode, got.path, got.rawQuery, rec.Code, tc.want)
		}
	}
}

func TestPathProxyStripRootIsSlash(t *testing.T) {
	p := newPathServer(t, helper.URLModeStrip)
	if _, got := p.path("/h/" + pathTestID + "/"); got.path != "/" {
		t.Errorf("the prefix alone reached the helper as %q, want /", got.path)
	}
}

func TestPathProxyEditsNoResponse(t *testing.T) {
	for _, mode := range []string{helper.URLModeStrip, helper.URLModeBase} {
		p := newPathServer(t, mode)
		rec, got := p.path("/h/" + pathTestID + "/x")
		if loc := rec.Header().Get("Location"); loc != "http://"+got.host+"/login" {
			t.Errorf("%s: Location was changed to %q", mode, loc)
		}
		if c := rec.Header().Get("Set-Cookie"); c != "a=1; Path=/; Max-Age=34560000" {
			t.Errorf("%s: Set-Cookie was changed to %q", mode, c)
		}
	}
}

func TestPathProxySendsNoPrefixHeader(t *testing.T) {
	for _, mode := range []string{helper.URLModeStrip, helper.URLModeBase} {
		p := newPathServer(t, mode)
		_, got := p.path("/h/" + pathTestID + "/x")
		for name := range got.header {
			if strings.Contains(strings.ToLower(name), "prefix") || strings.Contains(strings.ToLower(name), "root-path") {
				t.Errorf("%s: the helper got the header %s", mode, name)
			}
		}
	}
}

func TestPathProxyUpgradeGetsBackendHostAndOrigin(t *testing.T) {
	p := newPathServer(t, helper.URLModeStrip)
	_, got := p.path("/h/"+pathTestID+"/ws", "Upgrade", "websocket", "Connection", "Upgrade", "Origin", "http://localhost:4321")
	if got.host != p.backend.Host || got.origin != "http://"+p.backend.Host {
		t.Errorf("the upgrade reached the helper with Host %q and Origin %q, want the backend address %q", got.host, got.origin, p.backend.Host)
	}
}

func TestPathProxyRedirectsToTrailingSlash(t *testing.T) {
	p := newPathServer(t, helper.URLModeStrip)
	rec, _ := p.path("/h/" + pathTestID + "?folder=/home")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != pathTestID+"/?folder=/home" {
		t.Errorf("got %d to %q, want a redirect to the id with a slash and the query", rec.Code, rec.Header().Get("Location"))
	}
}

func TestPathProxyRoutesAnIDOnly(t *testing.T) {
	p := newPathServer(t, helper.URLModeStrip)
	if rec, _ := p.path("/h/code-server/x"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a name answered %d, want 503 as an id with no run does", rec.Code)
	}
	if rec, _ := p.path("/h/"); rec.Code != http.StatusNotFound {
		t.Errorf("/h/ answered %d, want 404", rec.Code)
	}
}

func TestEachRunAnswersOnItsOwnRouteOnly(t *testing.T) {
	path := newPathServer(t, helper.URLModeBase)
	rec := httptest.NewRecorder()
	path.s.serveSubdomainProxy(rec, httptest.NewRequest("GET", "http://x/", nil), pathTestID)
	if rec.Code != http.StatusNotFound {
		t.Errorf("a path run answered %d at its subdomain, want 404", rec.Code)
	}
	if got := path.s.proxies.GetByName("code-server"); got != nil {
		t.Error("the name link reached a path run")
	}

	sub := newPathServer(t, "")
	if rec, _ := sub.path("/h/" + pathTestID + "/x"); rec.Code != http.StatusNotFound {
		t.Errorf("a subdomain run answered %d under /h/, want 404", rec.Code)
	}
}
