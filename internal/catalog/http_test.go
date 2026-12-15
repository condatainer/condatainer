package catalog

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/utils"
)

// shortLimits shortens the limits of a read for one test.
func shortLimits(t *testing.T, connect, idle time.Duration) {
	t.Helper()
	oc, oi := indexConnect, indexIdle
	indexConnect, indexIdle = connect, idle
	t.Cleanup(func() { indexConnect, indexIdle = oc, oi })
}

// A read that keeps receiving bytes is not cut, however long it takes in total.
func TestReadHasNoTotalTimeLimit(t *testing.T) {
	shortLimits(t, time.Second, 250*time.Millisecond)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for range 8 {
			w.Write([]byte("0123456789")) //nolint:errcheck
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
	}))
	t.Cleanup(srv.Close)
	h := &httpBackend{src: &Source{Base: srv.URL}}
	data, err := h.readFresh(context.Background(), "index/recipes.json.gz")
	if err != nil || len(data) != 80 {
		t.Fatalf("read %d bytes, error %v; want 80 bytes", len(data), err)
	}
}

// A source that gets no connection fails at the connect time, naming the source's address.
func TestReadFailsWhenNoConnectionIsMade(t *testing.T) {
	shortLimits(t, 100*time.Millisecond, time.Minute)
	release := make(chan struct{})
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
	t.Cleanup(proxy.Close)
	t.Cleanup(func() { close(release) })
	proxyURL, _ := url.Parse(proxy.URL)
	h := &httpBackend{
		src:    &Source{Base: "https://example.invalid/catalog"},
		client: &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}},
	}
	_, err := h.readFresh(context.Background(), "index/recipes.json.gz")
	if !errors.Is(err, utils.ErrConnectTimeout) || !strings.Contains(err.Error(), "example.invalid") {
		t.Fatalf("error = %v, want %v naming the source", err, utils.ErrConnectTimeout)
	}
}
