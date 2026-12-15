package build

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/utils"
)

// fastRetries gives a fetch n retries with no wait.
func fastRetries(t *testing.T, n int) {
	t.Helper()
	old := retryWaits
	retryWaits = make([]time.Duration, n)
	t.Cleanup(func() { retryWaits = old })
}

// cutWriter passes on left bytes of a body and then drops the connection.
type cutWriter struct {
	http.ResponseWriter
	left int
}

func (c *cutWriter) Write(p []byte) (int, error) {
	if len(p) <= c.left {
		c.left -= len(p)
		return c.ResponseWriter.Write(p)
	}
	c.ResponseWriter.Write(p[:c.left]) //nolint:errcheck
	c.ResponseWriter.(http.Flusher).Flush()
	panic(http.ErrAbortHandler)
}

// seen is what one request asked.
type seen struct{ rng, ifRange string }

// fileServer serves body, with the ETag etag, as a real server does a range.
//   - cuts[i] is how many bytes of the response to request i get through before the connection drops. A request past the list is served whole.
type fileServer struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []seen
	body string
	etag string
	cuts []int
}

func newFileServer(t *testing.T, body, etag string, cuts ...int) *fileServer {
	t.Helper()
	f := &fileServer{body: body, etag: etag, cuts: cuts}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fileServer) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	i := len(f.reqs)
	f.reqs = append(f.reqs, seen{r.Header.Get("Range"), r.Header.Get("If-Range")})
	body, etag := f.body, f.etag
	f.mu.Unlock()
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	if i < len(f.cuts) {
		w = &cutWriter{w, f.cuts[i]}
	}
	http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
}

func (f *fileServer) requests() []seen {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]seen(nil), f.reqs...)
}

// fetchGenome fetches url as the input "genome" and returns its digest and the file that arrived.
func fetchGenome(t *testing.T, ctx context.Context, url string) (string, string, error) {
	t.Helper()
	dir := t.TempDir()
	got, files, err := fetchInputs(ctx, []recipe.Input{{Name: "genome", URL: url + "/genome.fa"}}, dir)
	if err != nil {
		return "", "", err
	}
	data, readErr := os.ReadFile(filepath.Join(dir, "genome", files["genome"]))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "genome", files["genome"]+".part")); !os.IsNotExist(statErr) {
		t.Error("a .part file was left behind")
	}
	return got[0].SHA256, string(data), nil
}

func TestFetchRetriesARefusedConnection(t *testing.T) {
	fastRetries(t, 5)
	const body = "assembly bytes"
	srv := newFileServer(t, body, `"v1"`, 0, 0)
	var log bytes.Buffer
	ctx := logging.WithLogger(context.Background(), slog.New(slog.NewTextHandler(&log, nil)))
	sum, data, err := fetchGenome(t, ctx, srv.URL)
	if err != nil || data != body || sum != sumOf(body) {
		t.Fatalf("fetch = %q, %v; want the body", data, err)
	}
	if len(srv.requests()) != 3 || strings.Count(log.String(), "retrying in") != 2 {
		t.Errorf("%d requests and log %q, want 3 requests and 2 retries", len(srv.requests()), log.String())
	}
}

// A body cut at K bytes continues from K, and the digest is that of the whole file.
func TestFetchContinuesWhereTheBodyBroke(t *testing.T) {
	fastRetries(t, 5)
	body := strings.Repeat("0123456789", 500)
	srv := newFileServer(t, body, `"v1"`, 1000)
	var log bytes.Buffer
	ctx := logging.WithLogger(context.Background(), slog.New(slog.NewTextHandler(&log, nil)))
	sum, data, err := fetchGenome(t, ctx, srv.URL)
	if err != nil || data != body || sum != sumOf(body) {
		t.Fatalf("fetch = %d bytes, %v; want the whole body", len(data), err)
	}
	reqs := srv.requests()
	if len(reqs) != 2 || reqs[1].rng != "bytes=1000-" || reqs[1].ifRange != `"v1"` {
		t.Errorf("requests = %+v, want a second asking for bytes=1000- with If-Range", reqs)
	}
	if !strings.Contains(log.String(), "resuming in") {
		t.Errorf("log = %q, want it to say it resumes", log.String())
	}
}

// A body that breaks again and again, each time after progress, finishes with fewer retries than breaks.
func TestFetchProgressDoesNotUseUpRetries(t *testing.T) {
	fastRetries(t, 2)
	body := strings.Repeat("0123456789", 500)
	srv := newFileServer(t, body, `"v1"`, 800, 800, 800, 800, 800)
	sum, data, err := fetchGenome(t, context.Background(), srv.URL)
	if err != nil || data != body || sum != sumOf(body) {
		t.Fatalf("fetch = %d bytes, %v; want the whole body", len(data), err)
	}
	if got := len(srv.requests()); got != 6 {
		t.Errorf("%d requests, want 6", got)
	}
}

// Without a validator the prefix cannot be trusted, so the file starts over.
func TestFetchStartsOverWithoutAValidator(t *testing.T) {
	fastRetries(t, 5)
	body := strings.Repeat("0123456789", 500)
	srv := newFileServer(t, body, "", 1000)
	sum, data, err := fetchGenome(t, context.Background(), srv.URL)
	if err != nil || data != body || sum != sumOf(body) {
		t.Fatalf("fetch = %d bytes, %v; want the whole body", len(data), err)
	}
	if reqs := srv.requests(); len(reqs) != 2 || reqs[1].rng != "" {
		t.Errorf("requests = %+v, want the second without a Range", reqs)
	}
}

// A weak ETag does not name bytes, so it is no validator either.
func TestFetchStartsOverWithAWeakETag(t *testing.T) {
	fastRetries(t, 5)
	body := strings.Repeat("0123456789", 500)
	srv := newFileServer(t, body, `W/"v1"`, 1000)
	if _, data, err := fetchGenome(t, context.Background(), srv.URL); err != nil || data != body {
		t.Fatalf("fetch = %d bytes, %v", len(data), err)
	}
	if reqs := srv.requests(); len(reqs) != 2 || reqs[1].rng != "" {
		t.Errorf("requests = %+v, want the second without a Range", reqs)
	}
}

// A server that ignores the range sends the whole file, which replaces the prefix.
func TestFetchTakesAWholeAnswerToARange(t *testing.T) {
	fastRetries(t, 5)
	body := strings.Repeat("0123456789", 500)
	var mu sync.Mutex
	var reqs []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, seen{r.Header.Get("Range"), r.Header.Get("If-Range")})
		first := len(reqs) == 1
		mu.Unlock()
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		if first {
			w = &cutWriter{w, 1000}
		}
		w.Write([]byte(body)) //nolint:errcheck
	}))
	defer srv.Close()
	sum, data, err := fetchGenome(t, context.Background(), srv.URL)
	if err != nil || data != body || sum != sumOf(body) {
		t.Fatalf("fetch = %d bytes, %v; want the whole body once", len(data), err)
	}
	if len(reqs) != 2 || reqs[1].rng == "" {
		t.Errorf("requests = %+v, want the second to ask for a range", reqs)
	}
}

// A file that changed between the attempts fails If-Range, so its two versions are never joined.
func TestFetchNeverJoinsTwoVersionsOfAFile(t *testing.T) {
	fastRetries(t, 5)
	old := strings.Repeat("o", 3000)
	next := strings.Repeat("n", 3200)
	srv := newFileServer(t, old, `"v1"`, 1000)
	var once sync.Once
	handler := srv.Config.Handler
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			once.Do(func() { srv.mu.Lock(); srv.body, srv.etag = next, `"v2"`; srv.mu.Unlock() })
		}
		handler.ServeHTTP(w, r)
	})
	sum, data, err := fetchGenome(t, context.Background(), srv.URL)
	if err != nil || data != next || sum != sumOf(next) {
		t.Fatalf("fetch = %d bytes, %v; want only the new file", len(data), err)
	}
}

// A 206 that begins elsewhere is not the rest of the file: it is asked again without a range.
func TestFetchAsksAgainWhenTheRangeIsWrong(t *testing.T) {
	fastRetries(t, 5)
	body := strings.Repeat("0123456789", 500)
	var mu sync.Mutex
	var reqs []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, seen{r.Header.Get("Range"), r.Header.Get("If-Range")})
		n := len(reqs)
		mu.Unlock()
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		switch {
		case n == 1:
			w = &cutWriter{w, 1000}
		case r.Header.Get("Range") != "":
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(body)-1, len(body)))
			w.WriteHeader(http.StatusPartialContent)
		}
		w.Write([]byte(body)) //nolint:errcheck
	}))
	defer srv.Close()
	sum, data, err := fetchGenome(t, context.Background(), srv.URL)
	if err != nil || data != body || sum != sumOf(body) {
		t.Fatalf("fetch = %d bytes, %v; want the whole body", len(data), err)
	}
	if len(reqs) != 3 || reqs[2].rng != "" {
		t.Errorf("requests = %+v, want a third without a range", reqs)
	}
}

// A .part file of an earlier run is not continued.
func TestFetchIgnoresAPartFileOfAnEarlierRun(t *testing.T) {
	fastRetries(t, 5)
	body := "assembly bytes"
	srv := newFileServer(t, body, `"v1"`)
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "genome"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "genome", "genome.fa.part"), []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, _, err := fetchInputs(context.Background(), []recipe.Input{{Name: "genome", URL: srv.URL + "/genome.fa"}}, dir)
	if err != nil || got[0].SHA256 != sumOf(body) {
		t.Fatalf("fetch = %+v, %v; want the digest of the body alone", got, err)
	}
	if reqs := srv.requests(); len(reqs) != 1 || reqs[0].rng != "" {
		t.Errorf("requests = %+v, want one without a range", reqs)
	}
}

// A host that refuses every attempt ends after six, and neither the error nor a retry line holds the link.
func TestFetchGivesUpAfterTheRetries(t *testing.T) {
	fastRetries(t, 5)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL + "/genome.fa?Signature=SECRET"
	srv.Close()
	var log bytes.Buffer
	ctx := logging.WithLogger(context.Background(), slog.New(slog.NewTextHandler(&log, nil)))
	_, _, err := fetchInputs(ctx, []recipe.Input{{Name: "genome", URL: url}}, t.TempDir())
	if err == nil || !strings.HasSuffix(err.Error(), "(after 6 attempts)") {
		t.Fatalf("error = %v, want it to end with the attempts", err)
	}
	if strings.Contains(err.Error(), "SECRET") || strings.Contains(log.String(), "SECRET") {
		t.Errorf("a link leaked: error %v, log %q", err, log.String())
	}
	if n := strings.Count(log.String(), "retrying in"); n != 5 {
		t.Errorf("%d retry lines, want 5", n)
	}
}

// A server that serves nothing and drops at once, with no .part left.
func TestFetchLeavesNoPartFileWhenItGivesUp(t *testing.T) {
	fastRetries(t, 2)
	srv := newFileServer(t, strings.Repeat("x", 100), `"v1"`, 10, 0, 0, 0)
	dir := t.TempDir()
	if _, _, err := fetchInputs(context.Background(), []recipe.Input{{Name: "genome", URL: srv.URL + "/genome.fa"}}, dir); err == nil {
		t.Fatal("expected the fetch to fail")
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "genome"))
	if len(entries) != 0 {
		t.Errorf("left behind: %v", entries)
	}
}

func TestFetchDoesNotRetryWhatWillNotChange(t *testing.T) {
	fastRetries(t, 5)
	for _, code := range []int{403, 404} {
		var mu sync.Mutex
		n := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			n++
			mu.Unlock()
			w.WriteHeader(code)
		}))
		_, _, err := fetchInputs(context.Background(), []recipe.Input{{Name: "genome", URL: srv.URL + "/genome.fa"}}, t.TempDir())
		srv.Close()
		if err == nil || n != 1 {
			t.Errorf("HTTP %d: %d requests, error %v; want one request", code, n, err)
		}
	}
}

func TestFetchRetriesAServerError(t *testing.T) {
	fastRetries(t, 5)
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		first := n == 1
		mu.Unlock()
		if first {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("assembly bytes")) //nolint:errcheck
	}))
	defer srv.Close()
	sum, _, err := fetchGenome(t, context.Background(), srv.URL)
	if err != nil || sum != sumOf("assembly bytes") || n != 2 {
		t.Errorf("fetch = %s, %v after %d requests; want success after 2", sum, err, n)
	}
}

// A server that cannot continue and cuts every body at the same point gets the file again from byte 0 each time, and each is a retry.
func TestFetchEndsWhenAServerCannotContinue(t *testing.T) {
	fastRetries(t, 5)
	body := strings.Repeat("0123456789", 500)
	srv := newFileServer(t, body, "", 1000, 1000, 1000, 1000, 1000, 1000, 1000, 1000)
	_, _, err := fetchInputs(context.Background(), []recipe.Input{{Name: "genome", URL: srv.URL + "/genome.fa"}}, t.TempDir())
	if err == nil || !strings.HasSuffix(err.Error(), "(after 7 attempts)") {
		t.Fatalf("error = %v, want it to end after 7 attempts: the first got 1000 bytes, then five that got no further, then the last", err)
	}
}

// fakeProxy listens for CONNECT requests and answers each with reply, which returns the bytes to send and whether to hang up after them.
// It returns the proxy's address and a count of the requests it has seen.
func fakeProxy(t *testing.T, reply func(n int) string) (string, func() int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var mu sync.Mutex
	n := 0
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			n++
			k := n
			mu.Unlock()
			go func() {
				defer conn.Close()
				buf := make([]byte, 4096)
				conn.Read(buf)                 //nolint:errcheck
				io.WriteString(conn, reply(k)) //nolint:errcheck
			}()
		}
	}()
	return ln.Addr().String(), func() int { mu.Lock(); defer mu.Unlock(); return n }
}

// throughProxy sends inputs through the proxy at addr for the test.
func throughProxy(t *testing.T, addr string) {
	t.Helper()
	old := inputProxy
	proxy, _ := url.Parse("http://" + addr)
	inputProxy = http.ProxyURL(proxy)
	t.Cleanup(func() { inputProxy = old })
}

// A proxy whose own connection out failed answers a CONNECT with a 5xx, which passes like any other 5xx.
func TestFetchRetriesAProxyThatCannotReachTheHost(t *testing.T) {
	fastRetries(t, 5)
	for _, tc := range []struct {
		name, reply string
		attempts    int
	}{
		{"502", "HTTP/1.1 502 Bad Gateway\r\n\r\n", 6},
		{"503", "HTTP/1.1 503 Service Unavailable\r\n\r\n", 6},
		{"504", "HTTP/1.1 504 Gateway Timeout\r\n\r\n", 6},
		{"407", "HTTP/1.1 407 Proxy Authentication Required\r\nProxy-Authenticate: Basic\r\n\r\n", 1},
		{"403", "HTTP/1.1 403 Forbidden\r\n\r\n", 1},
		// The proxy took the CONNECT and then went away: the handshake that follows reads nothing.
		{"tunnel dropped", "HTTP/1.1 200 Connection established\r\n\r\n", 6},
		{"closed at once", "", 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr, seen := fakeProxy(t, func(int) string { return tc.reply })
			throughProxy(t, addr)
			_, _, err := fetchInputs(context.Background(),
				[]recipe.Input{{Name: "genome", URL: "https://example.invalid/genome.fa?Signature=SECRET"}}, t.TempDir())
			if err == nil || seen() != tc.attempts {
				t.Fatalf("%d requests, error %v; want %d requests and an error", seen(), err, tc.attempts)
			}
			if strings.Contains(err.Error(), "SECRET") {
				t.Errorf("error leaked the link: %v", err)
			}
			if tc.attempts > 1 && !strings.HasSuffix(err.Error(), "(after 6 attempts)") {
				t.Errorf("error = %v, want it to end with the attempts", err)
			}
		})
	}
}

// A proxy that is not running is a refused connection.
func TestFetchRetriesAProxyThatIsNotRunning(t *testing.T) {
	fastRetries(t, 5)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	throughProxy(t, addr)
	var log bytes.Buffer
	ctx := logging.WithLogger(context.Background(), slog.New(slog.NewTextHandler(&log, nil)))
	_, _, err = fetchInputs(ctx, []recipe.Input{{Name: "genome", URL: "https://example.invalid/genome.fa"}}, t.TempDir())
	if err == nil || !strings.HasSuffix(err.Error(), "(after 6 attempts)") {
		t.Errorf("error = %v, want it to end with the attempts", err)
	}
}

// A connection that is never made fails each attempt at the connect time, and the fetch tries again.
func TestInputFetchRetriesAConnectThatGetsNoAnswer(t *testing.T) {
	fastRetries(t, 2)
	oldConnect := inputConnectTimeout
	inputConnectTimeout = 100 * time.Millisecond
	t.Cleanup(func() { inputConnectTimeout = oldConnect })

	var mu sync.Mutex
	asked := 0
	release := make(chan struct{})
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked++
		mu.Unlock()
		<-release
	}))
	t.Cleanup(proxy.Close)
	t.Cleanup(func() { close(release) })
	proxyURL, _ := url.Parse(proxy.URL)
	oldProxy := inputProxy
	inputProxy = http.ProxyURL(proxyURL)
	t.Cleanup(func() { inputProxy = oldProxy })

	start := time.Now()
	_, _, err := fetchInputs(context.Background(), []recipe.Input{{Name: "ref", URL: "https://example.invalid/ref.fa"}}, t.TempDir())
	if !errors.Is(err, utils.ErrConnectTimeout) {
		t.Fatalf("error = %v, want %v", err, utils.ErrConnectTimeout)
	}
	mu.Lock()
	defer mu.Unlock()
	if asked != 3 {
		t.Errorf("the proxy was asked %d times, want 3 (the first try and 2 retries)", asked)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("took %s, want about 3 connect times", elapsed)
	}
}
