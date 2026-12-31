package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper"
	internalproxy "github.com/condatainer/condatainer/internal/runtime/proxy"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// origHostKey is the context key for passing the original frontend Host header
// through the proxy rewrite hook so ModifyResponse can rewrite Location headers.
type origHostKey struct{}

// rewriteLocationResponse returns a ModifyResponse func that rewrites absolute
// Location headers pointing to the backend (http://127.0.0.1:port/...) to the
// original frontend host. Fixes apps like RStudio that issue absolute redirects
// using their own bound address (e.g. /auth-sign-in with --auth-none=1).
func rewriteLocationResponse(target *url.URL) func(*http.Response) error {
	backendPrefix := "http://" + target.Host
	return func(resp *http.Response) error {
		loc := resp.Header.Get("Location")
		if loc == "" || !strings.HasPrefix(loc, backendPrefix) {
			return nil
		}
		origHost, _ := resp.Request.Context().Value(origHostKey{}).(string)
		if origHost == "" {
			return nil
		}
		trimmedPath := strings.TrimPrefix(loc, backendPrefix)
		resp.Header.Set("Location", "http://"+origHost+trimmedPath)
		return nil
	}
}

// newReverseProxy creates the ReverseProxy of a subdomain helper for the given target.
// closeFunc is called on backend transport errors so the caller can evict the
// stale entry from the registry; the watcher will then attempt to reopen it.
func newReverseProxy(target *url.URL, transport http.RoundTripper, closeFunc func()) *httputil.ReverseProxy {
	rp := newProxyBase(hostRewrite(target), transport, closeFunc)
	rewriteLocation := rewriteLocationResponse(target)
	rp.ModifyResponse = func(resp *http.Response) error {
		if err := rewriteLocation(resp); err != nil {
			return err
		}
		return capCookiesResponse(resp)
	}
	return rp
}

// newPathProxy creates the ReverseProxy of a helper served under /h/{id}/.
//   - A non-empty strip is the prefix removed from the path before forwarding. An empty strip forwards the path as it is.
//   - No response is edited: the app is given the prefix, or writes relative URLs.
func newPathProxy(target *url.URL, transport http.RoundTripper, closeFunc func(), strip string) *httputil.ReverseProxy {
	rewrite := hostRewrite(target)
	return newProxyBase(func(pr *httputil.ProxyRequest) {
		if strip != "" {
			cutPrefix(pr.Out.URL, strip)
		}
		rewrite(pr)
	}, transport, closeFunc)
}

// cutPrefix removes prefix from the path of u, so a request for the prefix alone is "/".
func cutPrefix(u *url.URL, prefix string) {
	u.Path = "/" + strings.TrimPrefix(strings.TrimPrefix(u.Path, prefix), "/")
	if u.RawPath != "" {
		u.RawPath = "/" + strings.TrimPrefix(strings.TrimPrefix(u.RawPath, prefix), "/")
	}
}

// newProxyBase is a ReverseProxy with the streaming and error behavior every helper proxy shares.
func newProxyBase(rewrite func(*httputil.ProxyRequest), transport http.RoundTripper, closeFunc func()) *httputil.ReverseProxy {
	rp := &httputil.ReverseProxy{Rewrite: rewrite}
	rp.FlushInterval = -1 // flush immediately for streaming (R console, terminal)

	if transport != nil {
		rp.Transport = transport
	}
	rp.ErrorHandler = func(w http.ResponseWriter, req *http.Request, err error) {
		// Client disconnected — nothing to do; don't evict the healthy entry.
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		// Backend unreachable: evict so the watcher reopens on next tick.
		closeFunc()
		http.Error(w, "helper unreachable, retrying: "+err.Error(), http.StatusServiceUnavailable)
	}
	return rp
}

// proxyEntry holds a live reverse-proxy for one helper run.
type proxyEntry struct {
	rp   *httputil.ReverseProxy
	name string // helper script name (e.g. "code-server")
	mode string // helper.URLMode* the run was submitted with; empty is subdomain
	node string
	port int
	end  time.Time // when the run's walltime ends; zero when unknown
	stop func()    // closes the tunnel or exec relay; nil for a direct TCP entry
}

// onPath reports whether the helper is served under /h/{id}/ rather than at {id}.localhost.
func (e *proxyEntry) onPath() bool { return helper.PathURLMode(e.mode) }

// newEntryProxy builds the proxy that matches the mode of the run id.
func newEntryProxy(id, mode string, target *url.URL, transport http.RoundTripper, closeFunc func()) *httputil.ReverseProxy {
	switch mode {
	case helper.URLModeStrip:
		return newPathProxy(target, transport, closeFunc, helper.BasePath(id))
	case helper.URLModeBase:
		return newPathProxy(target, transport, closeFunc, "")
	}
	return newReverseProxy(target, transport, closeFunc)
}

// proxyRegistry caches one reverse-proxy per helper ID.
type proxyRegistry struct {
	mu         sync.RWMutex
	entries    map[string]*proxyEntry
	pending    map[string]struct{} // IDs with an in-flight Open() dial
	lastErrors map[string]string   // last Open() failure reason per ID
	failures   map[string]int      // consecutive failed Open() calls per ID
	ended      map[string]struct{} // IDs of helpers that ended, which are never opened again
	log        *slog.Logger
}

func newProxyRegistry(log *slog.Logger) *proxyRegistry {
	return &proxyRegistry{
		entries:    make(map[string]*proxyEntry),
		pending:    make(map[string]struct{}),
		lastErrors: make(map[string]string),
		failures:   make(map[string]int),
		ended:      make(map[string]struct{}),
		log:        log,
	}
}

// isLocalHost returns true when node refers to the current machine, meaning no
// SSH tunnel is needed (headless / same-node jobs).
func isLocalHost(node string) bool {
	if node == "localhost" || node == "127.0.0.1" || node == "::1" {
		return true
	}
	if h, err := os.Hostname(); err == nil && h == node {
		return true
	}
	return false
}

// Open creates (or returns existing) a reverse-proxy for the given helper. end is when the run's walltime ends, or zero.
//   - mode is the run's URL mode. It picks how the path is forwarded and whether responses are edited.
//   - Same-host and helper.connect=direct connect with no tunnel; otherwise the helper is reached through an SSH tunnel and/or the scheduler's exec into job jobID, as connect allows.
//   - A run behind a gate is reached at the app's socket, or at the gate's port with its token when the socket does not answer. The gate opens that port when asked.
//   - Dialing happens outside the registry lock, and concurrent Open() calls for the same ID are deduplicated via the pending set.
//   - A helper that ended is not opened, also when it ends while its tunnel is being dialed.
func (r *proxyRegistry) Open(id, name, mode, node string, port int, connect, jobID string, end time.Time) {
	r.mu.Lock()
	if _, ok := r.ended[id]; ok {
		r.mu.Unlock()
		return
	}
	if _, ok := r.entries[id]; ok {
		r.mu.Unlock()
		return
	}
	if _, ok := r.pending[id]; ok {
		r.mu.Unlock()
		return // another goroutine is already dialing
	}
	r.pending[id] = struct{}{}
	r.mu.Unlock()

	gate, err := helper.ReadGate(id)
	if err != nil {
		r.fail(id, fmt.Errorf("cannot read the helper's events: %w", err))
		return
	}

	direct := connect == helper.ConnectDirect
	if direct || isLocalHost(node) {
		addr := "127.0.0.1"
		if direct && !isLocalHost(node) {
			addr = node
		}
		var transport http.RoundTripper
		var stop func()
		token := gate.Token
		if isLocalHost(node) {
			if dial := r.dialSocket(id, gate, (&net.Dialer{}).DialContext); dial != nil {
				t := &http.Transport{DialContext: dial}
				transport, stop, token = t, t.CloseIdleConnections, ""
			}
		}
		if token != "" {
			if port, err = askGatePort(id); err != nil {
				r.fail(id, err)
				return
			}
		}
		target, _ := url.Parse(fmt.Sprintf("http://%s:%d", addr, port))
		rp := newEntryProxy(id, mode, target, transport, func() { r.Close(id) })
		sendGateToken(rp, token)

		r.mu.Lock()
		delete(r.pending, id)
		_, ended := r.ended[id]
		if _, ok := r.entries[id]; !ok && !ended {
			r.entries[id] = &proxyEntry{
				rp: rp, name: name, mode: mode, node: node, port: port, end: end, stop: stop,
			}
			delete(r.lastErrors, id)
			delete(r.failures, id)
			r.log.Debug("server: proxy with no tunnel", "id", id, "port", port, "socket", stop != nil)
		}
		r.mu.Unlock()
		return
	}

	// Dialing happens outside the lock — an SSH attempt may take up to 25 s on unreachable nodes.
	r.log.Debug("server: opening tunnel", "node", node, "id", id, "connect", connect)
	started := time.Now()
	dial, stop, done, err := r.establish(node, connect, jobID, gate.Socket)
	token := gate.Token
	if err == nil {
		if d := r.dialSocket(id, gate, dial); d != nil {
			dial, token = d, ""
		}
		if token != "" {
			if port, err = askGatePort(id); err != nil {
				stop()
			}
		}
	}
	took := time.Since(started).Round(time.Millisecond)

	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.pending, id)

	if err != nil {
		r.log.Warn("server: cannot open tunnel", "node", node, "id", id, "took", took, "err", err)
		r.lastErrors[id] = fmt.Sprintf("cannot reach %s: %v", node, err)
		r.failures[id]++
		return
	}
	// Double-check: another goroutine may have opened it, or the helper may have ended, while we were dialing.
	_, already := r.entries[id]
	if _, ended := r.ended[id]; already || ended {
		stop()
		return
	}

	target, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", port))
	transport := &http.Transport{DialContext: dial}
	rp := newEntryProxy(id, mode, target, transport, func() { r.Close(id) })
	sendGateToken(rp, token)

	// Watch for unexpected tunnel closure and clean up.
	go func() {
		<-done
		r.Close(id)
		stop()
	}()

	r.entries[id] = &proxyEntry{rp: rp, name: name, mode: mode, node: node, port: port, end: end, stop: stop}
	delete(r.lastErrors, id)
	delete(r.failures, id)
	r.log.Debug("server: proxy tunnel opened", "id", id, "node", node, "port", port, "socket", token != gate.Token, "took", took)
}

// fail records why the helper id could not be opened.
func (r *proxyRegistry) fail(id string, err error) {
	r.log.Warn("server: cannot open a helper", "id", id, "err", err)
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.pending, id)
	r.lastErrors[id] = err.Error()
	r.failures[id]++
}

// gatePortTimeout is how long a gate gets to open the port it is asked for.
var gatePortTimeout = 15 * time.Second

// askGatePort returns the port of the gate of run id, which opens it if it is closed.
func askGatePort(id string) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gatePortTimeout)
	defer cancel()
	return helper.OpenGatePort(ctx, id)
}

// socketProbeTimeout is how long the first answer from an app's socket may take.
const socketProbeTimeout = 10 * time.Second

// dialSocket returns a DialFunc that reaches the app's socket through dial whatever address it is given.
// It returns nil when the run has no socket, or when a first request to it gets no answer.
// A connection alone proves nothing, since system ssh accepts one before it reaches the node.
func (r *proxyRegistry) dialSocket(id string, gate helper.Gate, dial internalproxy.DialFunc) internalproxy.DialFunc {
	if gate.Socket == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), socketProbeTimeout)
	defer cancel()
	if err := probeSocket(ctx, dial, gate.Socket); err != nil {
		r.log.Debug("server: cannot reach the app's socket, asking for the gate's port", "id", id, "err", err)
		return nil
	}
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dial(ctx, "unix", gate.Socket)
	}
}

// probeSocket sends a request to the app at socket and succeeds on the first byte of any answer.
func probeSocket(ctx context.Context, dial internalproxy.DialFunc, socket string) error {
	conn, err := dial(ctx, "unix", socket)
	if err != nil {
		return err
	}
	defer conn.Close()                                      //nolint:errcheck
	stop := context.AfterFunc(ctx, func() { conn.Close() }) //nolint:errcheck
	defer stop()
	if _, err := conn.Write([]byte("HEAD / HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")); err != nil {
		return err
	}
	if _, err := conn.Read(make([]byte, 1)); err != nil {
		return fmt.Errorf("the app's socket gave no answer: %w", err)
	}
	return nil
}

// establish reaches the helper's node by the transports connect allows, in order:
// SSH, then the scheduler's exec into the job. connect "ssh" and "scheduler" try one.
func (r *proxyRegistry) establish(node, connect, jobID, appSocket string) (internalproxy.DialFunc, func(), <-chan struct{}, error) {
	var errs []string
	if connect != helper.ConnectScheduler {
		dial, stop, done, err := r.establishTunnel(node, appSocket)
		if err == nil {
			return dial, stop, done, nil
		}
		errs = append(errs, "ssh: "+err.Error())
		if connect == helper.ConnectSSH {
			return nil, nil, nil, errors.New(errs[0])
		}
	}
	dial, stop, done, err := r.establishExec(jobID)
	if err == nil {
		return dial, stop, done, nil
	}
	errs = append(errs, "scheduler: "+err.Error())
	return nil, nil, nil, errors.New(strings.Join(errs, "; "))
}

// establishExec runs this binary's relay inside running job jobID through the
// active scheduler; the binary must be readable at the same path on the node.
func (r *proxyRegistry) establishExec(jobID string) (internalproxy.DialFunc, func(), <-chan struct{}, error) {
	node, ok := scheduler.ActiveScheduler().(model.NodeExec)
	if !ok || jobID == "" {
		return nil, nil, nil, model.ErrExecUnsupported
	}
	prefix, err := node.JobExecCommand(jobID)
	if err != nil {
		return nil, nil, nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, nil, nil, err
	}
	dial, stop, done, err := internalproxy.DialViaExec(append(prefix, exe, "_proxy_relay"))
	if err == nil {
		r.log.Debug("server: exec relay started", "job", jobID)
	}
	return dial, stop, done, err
}

// establishTunnel opens an SSH tunnel to node with a socket path of its own, so
// tunnels to several nodes never share one. appSocket is the socket to reach there, or "". stop also removes the socket's directory.
func (r *proxyRegistry) establishTunnel(node, appSocket string) (internalproxy.DialFunc, func(), <-chan struct{}, error) {
	base, err := config.EnsureTmpDir()
	if err != nil {
		return nil, nil, nil, err
	}
	dir, err := os.MkdirTemp(base, "cnt-tunnel-")
	if err != nil {
		return nil, nil, nil, err
	}
	t, err := internalproxy.EstablishTunnel(node, filepath.Join(dir, "s.sock"), appSocket)
	if err != nil {
		os.RemoveAll(dir) //nolint:errcheck
		return nil, nil, nil, err
	}
	r.log.Debug("server: tunnel established", "node", node, "method", t.Method)
	return t.Dial, func() { t.Stop(); os.RemoveAll(dir) }, t.Done, nil //nolint:errcheck
}

// Failures returns how many Open() calls for a helper have failed in a row.
func (r *proxyRegistry) Failures(id string) int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.failures[id]
}

// Close removes the proxy entry for a helper and stops its SSH tunnel.
func (r *proxyRegistry) Close(id string) {
	r.mu.Lock()
	entry := r.entries[id]
	delete(r.entries, id)
	delete(r.pending, id)
	delete(r.lastErrors, id)
	delete(r.failures, id)
	r.mu.Unlock()
	if entry != nil && entry.stop != nil {
		entry.stop()
	}
}

// End closes the proxy of a helper that ended and lets no Open bring it back.
func (r *proxyRegistry) End(id string) {
	r.mu.Lock()
	r.ended[id] = struct{}{}
	r.mu.Unlock()
	r.Close(id)
}

// Restart lets Open serve a helper that ended and runs again.
func (r *proxyRegistry) Restart(id string) {
	r.mu.Lock()
	delete(r.ended, id)
	r.mu.Unlock()
}

// CloseAll closes every open proxy, so a shutting-down server leaves no tunnel behind.
func (r *proxyRegistry) CloseAll() {
	r.mu.RLock()
	ids := make([]string, 0, len(r.entries))
	for id := range r.entries {
		ids = append(ids, id)
	}
	r.mu.RUnlock()
	for _, id := range ids {
		r.Close(id)
	}
}

// Get returns the proxy entry for a helper, or nil if not open.
func (r *proxyRegistry) Get(id string) *proxyEntry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.entries[id]
}

// GetByName returns the earliest submitted active proxy entry whose helper name matches, or nil if none is open.
//   - Used for stable-name subdomain routing (e.g. code-server.localhost → earliest submitted running code-server instance).
//   - A helper served under /h/{id}/ has no name link, so it is never returned.
//   - IDs have the form "{name}-YYYYMMDD-HHMMSS", so the lexicographically smallest ID is the earliest submitted one.
//   - A job submitted earlier takes the name URL when it starts, even if a later submission is already running.
//   - The dashboard picks the card that shows the name link by the same ID order.
func (r *proxyRegistry) GetByName(name string) *proxyEntry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var oldestID string
	var oldest *proxyEntry
	for id, entry := range r.entries {
		if entry.name == name && !entry.onPath() && (oldestID == "" || id < oldestID) {
			oldestID = id
			oldest = entry
		}
	}
	return oldest
}

// LastError returns the most recent Open() failure reason for a helper, or "".
func (r *proxyRegistry) LastError(id string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.lastErrors[id]
}

// serveSubdomainProxy handles requests to {id}.localhost:{port} by forwarding to the helper's tunnel.
//   - The full request path is forwarded as-is — no URL rewriting needed since the service is at the root of its own subdomain.
//   - A run served under /h/{id}/ answers 404 here, because its app was started with the prefix.
//   - Lookup order: exact ID match first, then earliest submitted active instance by name (e.g. "code-server.localhost" → earliest submitted running code-server).
//   - A cookie the helper sets through the ID link has its age capped. The name link keeps the helper's own ages.
func (s *srv) serveSubdomainProxy(w http.ResponseWriter, r *http.Request, id string) {
	entry := s.proxies.Get(id)
	byID := entry != nil
	if entry == nil {
		entry = s.proxies.GetByName(id)
	}
	if entry == nil {
		msg := "no active tunnel for " + id
		if reason := s.proxies.LastError(id); reason != "" {
			msg += ": " + reason
		}
		http.Error(w, msg, http.StatusServiceUnavailable)
		return
	}
	if entry.onPath() {
		http.Error(w, id+" is served under "+helper.BasePath(id)+"/", http.StatusNotFound)
		return
	}
	// Store the original frontend Host so ModifyResponse can rewrite Location
	// headers that apps (e.g. RStudio) emit using their own bound address.
	ctx := context.WithValue(r.Context(), origHostKey{}, r.Host)
	// Cookies set through an id link, which is never opened again, expire with the run.
	if byID {
		ctx = context.WithValue(ctx, cookieCapKey{}, idCookieCap(entry.end, time.Now()))
	}
	entry.rp.ServeHTTP(w, r.WithContext(ctx))
}

// servePathProxy handles /h/{id}/... by forwarding to the helper's tunnel.
//   - /h/{id} redirects to /h/{id}/, because an app with relative URLs resolves its links against the trailing slash.
//   - Only an id is routed. A run served at {id}.localhost answers 404 here, and an id with no tunnel answers 503.
//   - A response is never edited. The proxy removes the prefix for a strip run and keeps it for a base run.
func (s *srv) servePathProxy(w http.ResponseWriter, r *http.Request) {
	id, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/h/"), "/")
	if id == "" {
		http.NotFound(w, r)
		return
	}
	if rest == "" && !strings.HasSuffix(r.URL.Path, "/") {
		// A relative Location keeps the redirect right behind a proxy that adds a prefix of its own.
		loc := id + "/"
		if r.URL.RawQuery != "" {
			loc += "?" + r.URL.RawQuery
		}
		w.Header().Set("Location", loc)
		w.WriteHeader(http.StatusFound)
		return
	}
	entry := s.proxies.Get(id)
	if entry == nil {
		msg := "no active tunnel for " + id
		if reason := s.proxies.LastError(id); reason != "" {
			msg += ": " + reason
		}
		http.Error(w, msg, http.StatusServiceUnavailable)
		return
	}
	if !entry.onPath() {
		http.Error(w, id+" is served at http://"+id+".localhost", http.StatusNotFound)
		return
	}
	entry.rp.ServeHTTP(w, r)
}

// isWebSocketUpgrade reports whether r is a WebSocket upgrade request.
func isWebSocketUpgrade(req *http.Request) bool {
	return strings.EqualFold(req.Header.Get("Upgrade"), "websocket")
}

// hostRewrite returns a rewrite func that rewrites req.Host and the
// Origin header to the backend address. This prevents host-header and
// WebSocket origin checks in apps like JupyterLab and code-server (which
// reject requests whose Host/Origin doesn't match their bound address) from
// blocking proxied requests that arrive with a subdomain Host header.
// It also drops the server's sign-in cookies and a gate header the browser sent from the request.
func hostRewrite(target *url.URL) func(*httputil.ProxyRequest) {
	origin := "http://" + target.Host
	return func(proxyReq *httputil.ProxyRequest) {
		req := proxyReq.Out
		originalHost := proxyReq.In.Host
		proxyReq.SetURL(target)
		// X-Forwarded headers should be injected ONLY for normal HTTP requests.
		// These are required by vscode-server on initial load so the correct client UI can be built.
		// However, during WebSocket upgrades, the match between Origin and X-Forwarded-Host is strictly verified by code-server.
		// Since the Origin is spoofed to 127.0.0.1 below, a mismatch and a 403/1006 error are caused if the real X-Forwarded-Host is passed.
		if !isWebSocketUpgrade(req) {
			proxyReq.SetXForwarded()
			req.Header.Set("X-Forwarded-Host", originalHost)
			if proto, ok := proxyReq.In.Context().Value(forwardedProtoKey{}).(string); ok {
				req.Header.Set("X-Forwarded-Proto", proto)
			}
		}
		// Overwrite the primary Host/Origin headers to satisfy backend binding checks.
		req.Host = target.Host
		if req.Header.Get("Origin") != "" {
			req.Header.Set("Origin", origin)
		}
		// The helper app never sees the server's sign-in cookie.
		stripTokenCookies(req.Header)
		req.Header.Del(helper.GateHeader)
	}
}

// sendGateToken makes rp send token to the gate in front of its helper. An empty token changes nothing.
func sendGateToken(rp *httputil.ReverseProxy, token string) {
	if token == "" {
		return
	}
	rewrite := rp.Rewrite
	rp.Rewrite = func(pr *httputil.ProxyRequest) {
		rewrite(pr)
		pr.Out.Header.Set(helper.GateHeader, token)
	}
}

// subdomainLabel returns the label of a Host such as "{label}.localhost:{port}", or "" for any other host.
func subdomainLabel(host string) string {
	// Safely strip port suffix, ignoring the error if no port exists.
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	const suffix = ".localhost"
	if strings.HasSuffix(host, suffix) {
		return host[:len(host)-len(suffix)]
	}
	return ""
}

// hostDispatch wraps the dashboard mux with subdomain-based proxy routing.
// Requests to {id}.localhost:{port} are forwarded to the matching helper tunnel;
// all other requests (localhost:{port}) are handled by the dashboard mux.
func (s *srv) hostDispatch(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id := subdomainLabel(r.Host); id != "" {
			s.serveSubdomainProxy(w, r, id)
			return
		}
		next.ServeHTTP(w, r)
	})
}
