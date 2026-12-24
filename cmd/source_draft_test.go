package cmd

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/catalog/source/upstream"
)

func TestSourceDraftRefuses(t *testing.T) {
	dir := t.TempDir()
	if _, err := run(t, "source", "draft", "-o", dir, "https://example.org/app-1.2.tar.gz"); err == nil || !strings.Contains(err.Error(), "npm:package") {
		t.Errorf("a link that is no project: %v", err)
	}
	recipe := filepath.Join(dir, "app-template")
	if err := writeDraft(recipe, "text"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "source", "draft", "-o", dir, "https://github.com/o/app"); err == nil || !strings.Contains(err.Error(), "--name") {
		t.Errorf("a recipe that is there: %v", err)
	}
	if err := writeDraft(recipe, "other"); err == nil {
		t.Error("a recipe is overwritten")
	}
	if data, _ := os.ReadFile(recipe); string(data) != "text" {
		t.Errorf("the recipe is %q", data)
	}
}

func TestCondaHas(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/package/bioconda/app":
			w.Write([]byte(`{"versions":["1.9","1.10"]}`)) //nolint:errcheck
		case "/package/broken/app":
			http.Error(w, "", http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := upstream.New()
	c.Conda, c.Waits = srv.URL, nil
	for _, tc := range []struct{ channels, want string }{
		{"conda-forge bioconda", "app 1.10 is on bioconda, so it may not need a recipe"},
		{"broken", "cannot check whether broken has app"},
		{"conda-forge", ""},
	} {
		got := strings.Join(condaHas(t.Context(), c, "app", strings.Fields(tc.channels)), "\n")
		if (got == "") != (tc.want == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.channels, got, tc.want)
		}
	}
}
