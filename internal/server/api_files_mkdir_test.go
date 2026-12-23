package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMkdir checks that POST /api/fs creates one folder by a bare name, and
// refuses an existing name and a path.
func TestMkdir(t *testing.T) {
	root := t.TempDir()
	post := func(body string) int {
		r := httptest.NewRequest(http.MethodPost, "/api/fs?path="+url.QueryEscape(root), strings.NewReader(body))
		w := httptest.NewRecorder()
		(&srv{}).handleFS(w, r)
		return w.Code
	}

	if code := post(`{"name":"results"}`); code != http.StatusOK {
		t.Fatalf("create: status = %d, want 200", code)
	}
	if info, err := os.Stat(filepath.Join(root, "results")); err != nil || !info.IsDir() {
		t.Fatalf("results is not a folder: %v", err)
	}
	if code := post(`{"name":"results"}`); code != http.StatusConflict {
		t.Errorf("existing name: status = %d, want 409", code)
	}
	for _, name := range []string{"", ".", "..", "a/b", "/tmp/x"} {
		if code := post(`{"name":"` + name + `"}`); code != http.StatusBadRequest {
			t.Errorf("name %q: status = %d, want 400", name, code)
		}
	}
}
