package utils

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// get sends one GET under a guard and reads the body, and returns the guard's error.
func get(t *testing.T, url string, connect, idle time.Duration) error {
	t.Helper()
	ctx, g := NewGuard(context.Background(), connect, idle)
	defer g.Stop()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	resp, err := (&http.Client{Transport: &http.Transport{}}).Do(req)
	if err != nil {
		return g.Err(err)
	}
	defer resp.Body.Close()
	_, err = io.Copy(io.Discard, g.Body(resp.Body))
	return g.Err(err)
}

func TestGuardCutsAConnectThatGetsNoAnswer(t *testing.T) {
	// A proxy that takes the CONNECT and says nothing leaves the request waiting for its connection.
	release := make(chan struct{})
	silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
	defer silent.Close()
	defer close(release)
	ctx, g := NewGuard(context.Background(), 100*time.Millisecond, 0)
	defer g.Stop()
	proxyURL, _ := url.Parse(silent.URL)
	tr := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.invalid/", nil)
	start := time.Now()
	_, err := (&http.Client{Transport: tr}).Do(req)
	err = g.Err(err)
	if !errors.Is(err, ErrConnectTimeout) {
		t.Fatalf("error = %v, want %v", err, ErrConnectTimeout)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("took %s, want about the connect time", elapsed)
	}
}

func TestGuardCutsABodyThatGoesQuiet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("partial")) //nolint:errcheck
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	if err := get(t, srv.URL, 0, 100*time.Millisecond); !errors.Is(err, ErrIdleTimeout) {
		t.Fatalf("error = %v, want %v", err, ErrIdleTimeout)
	}
}

func TestGuardKeepsABodyThatKeepsArriving(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for range 8 {
			w.Write([]byte("0123456789")) //nolint:errcheck
			w.(http.Flusher).Flush()
			time.Sleep(50 * time.Millisecond)
		}
	}))
	defer srv.Close()
	if err := get(t, srv.URL, 0, 200*time.Millisecond); err != nil {
		t.Fatalf("a steady body ended with %v", err)
	}
}

func TestGuardReturnsOtherErrorsAsTheyAre(t *testing.T) {
	_, g := NewGuard(context.Background(), 0, 0)
	defer g.Stop()
	want := errors.New("other")
	if got := g.Err(want); got != want {
		t.Errorf("Err = %v, want the error unchanged", got)
	}
	if g.Err(nil) != nil {
		t.Error("Err(nil) is not nil")
	}
}
