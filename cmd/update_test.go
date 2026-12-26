package cmd

import (
	"compress/gzip"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/config"
)

func TestLibexecHostError(t *testing.T) {
	if err := libexecHostError(true); !errors.Is(err, errLibexecInContainer) {
		t.Errorf("libexecHostError(true) = %v, want errLibexecInContainer", err)
	}
	if err := libexecHostError(false); err != nil {
		t.Errorf("libexecHostError(false) = %v, want nil", err)
	}
}

// indexServer serves a source with one recipe and one helper, and counts the reads of each file.
func indexServer(t *testing.T) (*httptest.Server, map[string]int) {
	t.Helper()
	files := map[string]string{
		"/" + catalog.RecipeIndex: `{"schema_version":1,"recipes":{"a/1":{"path":"recipes/a/1"}}}`,
		"/" + catalog.HelperIndex: `{"schema_version":1,"helpers":{"web":{"path":"helpers/web","sha256":"00"}}}`,
	}
	reads := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		reads[r.URL.Path]++
		zw := gzip.NewWriter(w)
		zw.Write([]byte(body)) //nolint:errcheck
		zw.Close()
	}))
	t.Cleanup(srv.Close)
	prev := config.Global.Sources
	config.Global.Sources = []catalog.Spec{{Name: "web", Base: srv.URL}}
	config.ResetCatalog()
	t.Cleanup(func() { config.Global.Sources = prev; config.ResetCatalog() })
	return srv, reads
}

// An update reads each index once and leaves both cached for the next command.
func TestUpdateFetchesEachIndexOnce(t *testing.T) {
	_, reads := indexServer(t)
	for i := 1; i <= 2; i++ {
		out := captureFile(t, &os.Stderr, func() {
			if err := refreshSources(t.Context()); err != nil {
				t.Error(err)
			}
		})
		if !strings.Contains(out, "1 recipe and 1 helper available") {
			t.Errorf("update %d printed %q", i, out)
		}
		config.ResetCatalog()
		cat, err := config.OpenCatalog(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		cat.Entries(t.Context())
		for path, n := range reads {
			if n != i {
				t.Errorf("after update %d, %s was read %d times", i, path, n)
			}
		}
	}
}

// With no source reachable an update fails, and the cached index still answers.
func TestUpdateKeepsTheCacheOfAnUnreachableSource(t *testing.T) {
	srv, _ := indexServer(t)
	captureFile(t, &os.Stderr, func() {
		if err := refreshSources(t.Context()); err != nil {
			t.Error(err)
		}
	})
	srv.Close()
	if err := refreshSources(t.Context()); !errors.Is(err, errNoSourceRefreshed) {
		t.Errorf("err = %v, want errNoSourceRefreshed", err)
	}
	cat, err := config.OpenCatalog(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if n := len(cat.Entries(t.Context())); n != 1 {
		t.Errorf("%d recipes left, want the cached one", n)
	}
}
