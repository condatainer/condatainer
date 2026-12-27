package upstream

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/catalog/source/autoupdate"
	"github.com/condatainer/condatainer/internal/testenv"
)

// A registry is read with the saved logins, so the tests see none of the user's.
func TestMain(m *testing.M) {
	cleanup := testenv.Isolate()
	code := m.Run()
	cleanup()
	os.Exit(code)
}

// testClient is a client whose every service is the handler, with no real waits.
func testClient(t *testing.T, handler http.HandlerFunc) (*Client, string) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	c := New()
	c.Conda, c.NPM, c.PyPI, c.GitHub, c.DockerHub = server.URL, server.URL, server.URL, server.URL, server.URL
	c.Waits = []time.Duration{0, 0}
	return c, server.URL
}

// pages answers each request URI with its body, and 404 for any other.
func pages(bodies map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, ok := bodies[r.URL.RequestURI()]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, strings.ReplaceAll(body, "SERVER", "http://"+r.Host))
	}
}

func gzipped(s string) string {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = io.WriteString(w, s)
	_ = w.Close()
	return b.String()
}

func TestVersionsOfEachSource(t *testing.T) {
	releases := make([]string, 100)
	for i := range releases {
		releases[i] = fmt.Sprintf(`{"tag_name":"v1.%d.0"}`, i)
	}
	c, server := testClient(t, pages(map[string]string{
		"/package/bioconda/star":                                 `{"versions":["2.7.11b","2.7.0b"]}`,
		"/@scope%2Fname":                                         `{"versions":{"1.0.0":{},"2.0.0-rc1":{}}}`,
		"/pypi/tool/json":                                        `{"releases":{"1.0":[{"yanked":false}],"1.1":[{"yanked":true}],"2.0rc1":[{}],"3.0":[]}}`,
		"/repos/o/r/releases?per_page=100&page=1":                "[" + strings.Join(releases, ",") + "]",
		"/repos/o/r/releases?per_page=100&page=2":                `[{"tag_name":"v2.0.0"},{"tag_name":"v3.0.0","prerelease":true},{"tag_name":"v4.0.0","draft":true}]`,
		"/v2/repositories/library/img/tags?page_size=100&name=a": `{"results":[{"name":"1-a"}],"next":"SERVER/next"}`,
		"/next": `{"results":[{"name":"2-a"}]}`,
		"/v2/repositories/library/img/tags?page_size=100&name=b": `{"results":[{"name":"3-b"}]}`,
		"/v2/o/img/tags/list": `{"tags":["1.0","latest"]}`,
		"/list":               `release_41/ release_42/`,
		"/Packages.gz":        gzipped("Package: a\nVersion: 1.2\n"),
		"/v.json":             `{"a":{"b":[{"id":"x-1.5"},{"id":7},{"other":1}]}}`,
		"/m.xml":              `<metadata><versioning><versions><version>1.0</version><version> 2.0 </version></versions></versioning></metadata>`,
	}))
	host := strings.TrimPrefix(server, "http://")
	last := "1.99.0"
	for _, tc := range []struct {
		line autoupdate.Update
		want []string
	}{
		{autoupdate.Update{Source: "conda", Query: "bioconda::star"}, []string{"2.7.11b", "2.7.0b"}},
		{autoupdate.Update{Source: "npm", Query: "@scope/name", Regex: "@semver"}, []string{"1.0.0"}},
		{autoupdate.Update{Source: "pypi", Query: "tool", Regex: "@version"}, []string{"1.0", "1.1", "3.0"}},
		{autoupdate.Update{Source: "docker", Query: "img", Filter: []string{"a", "b"}, Regex: `^(\d+)-[ab]$`}, []string{"1", "2", "3"}},
		{autoupdate.Update{Source: "docker", Query: host + "/o/img", Regex: "@version"}, []string{"1.0"}},
		{autoupdate.Update{Source: "listing", Query: server + "/list", Regex: `release_(\d+)/`}, []string{"41", "42"}},
		{autoupdate.Update{Source: "listing", Query: server + "/Packages.gz", Regex: `Package: a\nVersion: (\S+)`}, []string{"1.2"}},
		{autoupdate.Update{Source: "json", Query: server + "/v.json", Path: "a.b[].id", Regex: `(\d[\d.]*)$`}, []string{"1.5", "7"}},
		{autoupdate.Update{Source: "xml", Query: server + "/m.xml", Path: "versioning/versions/version"}, []string{"1.0", "2.0"}},
	} {
		got, err := c.Versions(context.Background(), tc.line)
		if err != nil || !slices.Equal(got.Values, tc.want) {
			t.Errorf("%s %s: got %v, err %v, want %v", tc.line.Source, tc.line.Query, got.Values, err, tc.want)
		}
	}
	pypi, err := c.Versions(context.Background(), autoupdate.Update{Source: "pypi", Query: "tool"})
	if err != nil || len(pypi.Withdrawn) != 2 || !pypi.Withdrawn["1.1"] || !pypi.Withdrawn["3.0"] {
		t.Errorf("withdrawn = %v, err = %v", pypi.Withdrawn, err)
	}
	github, err := c.Versions(context.Background(), autoupdate.Update{Source: "github", Query: "o/r", Regex: "@semver"})
	if err != nil || len(github.Values) != 101 || !slices.Contains(github.Values, last) || !slices.Contains(github.Values, "2.0.0") ||
		slices.Contains(github.Values, "3.0.0") || slices.Contains(github.Values, "4.0.0") {
		t.Errorf("github gave %d values, err %v: want both pages, and no pre-release or draft", len(github.Values), err)
	}
}

func TestVersionsOfAGitRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	repo := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "x"},
		{"-c", "tag.gpgsign=false", "tag", "v1.0.0"},
	} {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	got, err := New().Versions(context.Background(), autoupdate.Update{Source: "git", Query: repo, Regex: "@semver"})
	if err != nil || !slices.Equal(got.Values, []string{"1.0.0"}) {
		t.Errorf("got %v, err %v", got.Values, err)
	}
}

// A request that may pass is tried three times, one that cannot is tried once, and each answer is kept.
func TestRetryAndCache(t *testing.T) {
	hits := map[string]int{}
	c, server := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		hits[r.URL.Path]++
		switch r.URL.Path {
		case "/flaky":
			if hits[r.URL.Path] < 3 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			_, _ = io.WriteString(w, "v1")
		case "/down":
			w.WriteHeader(http.StatusTooManyRequests)
		case "/limit":
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	})
	for path, want := range map[string]int{"/flaky": 3, "/down": 3, "/gone": 1, "/limit": 1} {
		line := autoupdate.Update{Source: "listing", Query: server + path, Regex: `v(\d)`}
		_, err := c.Versions(context.Background(), line)
		_, again := c.Versions(context.Background(), line)
		if hits[path] != want || (err == nil) != (path == "/flaky") || (again == nil) != (err == nil) {
			t.Errorf("%s: %d request(s), want %d; err %v, again %v", path, hits[path], want, err, again)
		}
		if path == "/limit" && !strings.Contains(err.Error(), "GITHUB_TOKEN") {
			t.Errorf("err = %v", err)
		}
	}
}

// A request is given up when it cannot connect, or is connected and gets no answer, and says which.
func TestTimeout(t *testing.T) {
	stop := make(chan struct{})
	c, server := testClient(t, func(w http.ResponseWriter, r *http.Request) { <-stop })
	t.Cleanup(func() { close(stop) })
	// It takes the TCP connection and never sets up TLS.
	mute, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mute.Close() })
	c.Waits = nil
	for _, tc := range []struct {
		url, want        string
		connect, timeout time.Duration
	}{
		{server + "/", "did not answer", time.Minute, 50 * time.Millisecond},
		{"https://" + mute.Addr().String() + "/", "could not be connected to", 50 * time.Millisecond, time.Minute},
	} {
		c.Connect, c.Timeout = tc.connect, tc.timeout
		_, err := c.Versions(context.Background(), autoupdate.Update{Source: "listing", Query: tc.url, Regex: "(1)"})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.url, err, tc.want)
		}
	}
}

// git is given up in time too, although the program it starts holds its output open.
func TestGitTimeout(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	stop := make(chan struct{})
	c, server := testClient(t, func(w http.ResponseWriter, r *http.Request) { <-stop })
	t.Cleanup(func() { close(stop) })
	c.Waits, c.Timeout = nil, 300*time.Millisecond
	started := time.Now()
	_, err := c.Versions(context.Background(), autoupdate.Update{Source: "git", Query: server + "/r.git", Regex: "@semver"})
	if err == nil || !strings.Contains(err.Error(), "did not answer in 300ms") {
		t.Errorf("err = %v, want that it did not answer", err)
	}
	if took := time.Since(started); took > c.Timeout+gitWaitDelay+3*time.Second {
		t.Errorf("git was given up after %s", took)
	}
}

// A registry is given up when no page comes in time, not when the whole list takes longer.
func TestRegistryPages(t *testing.T) {
	var mu sync.Mutex
	hits := 0
	stop := make(chan struct{})
	c, server := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/o/mute/tags/list" {
			mu.Lock()
			hits++
			mu.Unlock()
			<-stop
			return
		}
		page := len(r.URL.Query().Get("last"))
		time.Sleep(200 * time.Millisecond)
		if page < 3 {
			w.Header().Set("Link", fmt.Sprintf(`</v2/o/slow/tags/list?last=%s>; rel="next"`, strings.Repeat("x", page+1)))
		}
		_, _ = fmt.Fprintf(w, `{"tags":["%d"]}`, page)
	})
	t.Cleanup(func() { close(stop) })
	host := strings.TrimPrefix(server, "http://")
	c.Timeout, c.Waits = 600*time.Millisecond, nil

	got, err := c.Versions(context.Background(), autoupdate.Update{Source: "docker", Query: host + "/o/slow"})
	if err != nil || !slices.Equal(got.Values, []string{"0", "1", "2", "3"}) {
		t.Errorf("slow list: got %v, err %v", got.Values, err)
	}
	for range 2 {
		_, err = c.Versions(context.Background(), autoupdate.Update{Source: "docker", Query: host + "/o/mute"})
		if err == nil || !strings.Contains(err.Error(), "sent no page of tags") {
			t.Errorf("err = %v", err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if hits != 1 {
		t.Errorf("%d request(s), want 1: a failure is kept", hits)
	}
}

// The token goes to GitHub and nowhere else.
func TestGitHubToken(t *testing.T) {
	var got []string
	record := func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, "[]")
	}
	c, _ := testClient(t, record)
	other := httptest.NewServer(http.HandlerFunc(record))
	t.Cleanup(other.Close)
	c.GitHubToken = "secret"
	_, _ = c.Versions(context.Background(), autoupdate.Update{Source: "github", Query: "o/r"})
	_, _ = c.Versions(context.Background(), autoupdate.Update{Source: "listing", Query: other.URL + "/", Regex: "(1)"})
	if !slices.Equal(got, []string{"Bearer secret", ""}) {
		t.Errorf("Authorization = %q", got)
	}
}

// Only 404 and 410 say a file is missing.
//   - A server that refuses HEAD is asked for one byte, and the body it sends is not read.
//   - A HEAD with no answer is tried again as a HEAD.
//   - Each answer is kept.
func TestExists(t *testing.T) {
	var mu sync.Mutex
	asked := map[string][]string{}
	stop := make(chan struct{})
	c, server := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked[r.URL.Path] = append(asked[r.URL.Path], r.Method)
		mu.Unlock()
		switch {
		case r.URL.Path == "/there":
		case r.URL.Path == "/no-head" && r.Method == http.MethodHead:
			w.WriteHeader(http.StatusMethodNotAllowed)
		case r.URL.Path == "/no-head" && r.Header.Get("Range") == "bytes=0-0":
			// The whole file, which never ends.
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-stop
		case r.URL.Path == "/broken":
			w.WriteHeader(http.StatusInternalServerError)
		case r.URL.Path == "/mute":
			<-stop
		default:
			http.NotFound(w, r)
		}
	})
	t.Cleanup(func() { close(stop) })
	c.Timeout = 500 * time.Millisecond
	for _, tc := range []struct {
		path            string
		missing, failed bool
		requests        string
	}{
		{"/there", false, false, "HEAD"},
		{"/no-head", false, false, "HEAD GET"},
		{"/absent", true, false, "HEAD"},
		{"/broken", false, true, "HEAD GET HEAD GET HEAD GET"},
		{"/mute", false, true, "HEAD HEAD HEAD"},
	} {
		for range 2 {
			missing, err := c.Exists(context.Background(), server+tc.path)
			if missing != tc.missing || (err != nil) != tc.failed {
				t.Errorf("%s: missing %v, err %v", tc.path, missing, err)
			}
		}
		mu.Lock()
		if got := strings.Join(asked[tc.path], " "); got != tc.requests {
			t.Errorf("%s: asked %q, want %q", tc.path, got, tc.requests)
		}
		mu.Unlock()
	}
}
