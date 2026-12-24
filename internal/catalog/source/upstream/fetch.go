// Package upstream asks the places an #AUTOUPDATE: line names for the versions they have.
package upstream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"time"
)

const (
	userAgent = "condatainer-source-update"
	maxPages  = 200
	maxBody   = 256 << 20
)

// Client asks upstreams, and remembers each answer, a failure too, for as long as it lives.
type Client struct {
	// The service of each source that has one address. A test points them at its own server.
	Conda, NPM, PyPI, GitHub, GitLab, Codeberg, Gitea, DockerHub string
	// GitHubToken is sent to GitHub only.
	GitHubToken string
	// Connect is how long building a connection may take, and Timeout how long a request may then go without a byte.
	Connect, Timeout time.Duration
	// Waits is the pause before each further try.
	Waits []time.Duration

	http  *http.Client
	cache map[string]*answer
}

type answer struct {
	body []byte
	err  error
}

// New returns a client of the public services.
func New() *Client {
	return &Client{
		Conda:     "https://api.anaconda.org",
		NPM:       "https://registry.npmjs.org",
		PyPI:      "https://pypi.org",
		GitHub:    "https://api.github.com",
		GitLab:    "https://gitlab.com",
		Codeberg:  "https://codeberg.org",
		Gitea:     "https://gitea.com",
		DockerHub: "https://hub.docker.com",
		Connect:   5 * time.Second,
		Timeout:   20 * time.Second,
		Waits:     []time.Duration{5 * time.Second, 15 * time.Second},
		http:      &http.Client{},
		cache:     map[string]*answer{},
	}
}

// StatusError is an answer that is not a success.
type StatusError struct {
	Code    int
	URL     string
	limited bool
}

func (e *StatusError) Error() string {
	text := fmt.Sprintf("%s answered HTTP %d", e.URL, e.Code)
	if e.limited {
		text += ", the request limit; set GITHUB_TOKEN for a higher one"
	}
	return text
}

// transient marks a failure that a further try may not meet: no answer, a timeout, HTTP 429 or 5xx.
type transient struct{ error }

func (t transient) Unwrap() error { return t.error }

// retry runs ask, and again after each wait while it fails in a way that may pass.
func (c *Client) retry(ctx context.Context, ask func() error) error {
	for i := 0; ; i++ {
		err := ask()
		var again transient
		if err == nil || !errors.As(err, &again) || i >= len(c.Waits) || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(c.Waits[i]):
		}
	}
}

// get returns the body of url, asked for once in the life of the client.
func (c *Client) get(ctx context.Context, url string) ([]byte, error) {
	a, ok := c.cache[url]
	if !ok {
		a = &answer{}
		a.err = c.retry(ctx, func() (err error) {
			a.body, err = c.once(ctx, http.MethodGet, url, false)
			return err
		})
		c.cache[url] = a
	}
	return a.body, a.err
}

// once sends one request. It is given up when a connection takes over c.Connect, or c.Timeout passes without a byte.
// A probe asks only whether url answers: a GET asks for one byte, and no body is read.
func (c *Client) once(ctx context.Context, method, url string, probe bool) ([]byte, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	silent := fmt.Errorf("%s did not answer in %s", url, c.Timeout)
	unreached := fmt.Errorf("%s could not be connected to in %s", url, c.Connect)
	idle := time.AfterFunc(c.Timeout, func() { cancel(silent) })
	defer idle.Stop()
	connecting := time.AfterFunc(c.Connect, func() { cancel(unreached) })
	connecting.Stop()
	defer connecting.Stop()
	// Each redirect asks for a connection of its own.
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) {
			idle.Reset(c.Timeout)
			connecting.Reset(c.Connect)
		},
		GotConn: func(httptrace.GotConnInfo) {
			connecting.Stop()
			idle.Reset(c.Timeout)
		},
	})
	failed := func(err error) error {
		if cause := context.Cause(ctx); errors.Is(cause, silent) || errors.Is(cause, unreached) {
			err = cause
		}
		return transient{err}
	}

	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	if probe && method == http.MethodGet {
		req.Header.Set("Range", "bytes=0-0")
	}
	if c.GitHubToken != "" && strings.HasPrefix(url, c.GitHub+"/") {
		req.Header.Set("Authorization", "Bearer "+c.GitHubToken)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, failed(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		bad := &StatusError{Code: resp.StatusCode, URL: url,
			limited: resp.Header.Get("X-RateLimit-Remaining") == "0" && (resp.StatusCode == 403 || resp.StatusCode == 429)}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			return nil, transient{bad}
		}
		return nil, bad
	}
	// A server may answer a request for one byte with the whole file.
	if probe {
		return nil, nil
	}
	body, err := io.ReadAll(io.LimitReader(progress{resp.Body, func() { idle.Reset(c.Timeout) }}, maxBody+1))
	if err != nil {
		return nil, failed(err)
	}
	if len(body) > maxBody {
		return nil, fmt.Errorf("%s answered with more than %d MiB", url, maxBody>>20)
	}
	return body, nil
}

// progress calls moved for each read that gives bytes.
type progress struct {
	r     io.Reader
	moved func()
}

func (p progress) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.moved()
	}
	return n, err
}

// Exists reports whether the file at url is there. missing is a definite no, and err any other reason it could not be told.
//   - Some servers refuse HEAD and serve GET, so a HEAD answered with a failure is asked again as a GET.
//   - A HEAD that gets no answer is not.
//   - The answer is kept, as for get.
func (c *Client) Exists(ctx context.Context, url string) (missing bool, err error) {
	gone := func(err error) bool {
		var status *StatusError
		return errors.As(err, &status) && (status.Code == http.StatusNotFound || status.Code == http.StatusGone)
	}
	a, ok := c.cache["probe "+url]
	if !ok {
		a = &answer{}
		a.err = c.retry(ctx, func() error {
			_, err := c.once(ctx, http.MethodHead, url, true)
			var status *StatusError
			if !errors.As(err, &status) || gone(err) {
				return err
			}
			_, err = c.once(ctx, http.MethodGet, url, true)
			return err
		})
		c.cache["probe "+url] = a
	}
	if gone(a.err) {
		return true, nil
	}
	return false, a.err
}
