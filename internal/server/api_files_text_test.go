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

// The page shows these answers as they are, so they name the file and no request field.
func TestFileAnswersNameTheFile(t *testing.T) {
	root := t.TempDir()
	file, missing := filepath.Join(root, "a.txt"), filepath.Join(root, "missing")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	at := func(path string) string { return url.QueryEscape(path) }
	s := &srv{}
	for _, c := range []struct {
		method, target, body string
		handle               http.HandlerFunc
		want                 string
	}{
		{http.MethodPatch, "/api/fs?path=" + at(file), `{"new_name":"b/c"}`, s.handleFS, badFileName},
		{http.MethodPatch, "/api/fs?path=" + at(file), `{"dest_dir":"` + file + `"}`, s.handleFS, file + " is not a directory"},
		{http.MethodPost, "/api/fs/copy?path=" + at(file), `{"dest_dir":"` + file + `"}`, s.handleFSCopy, file + " is not a directory"},
		{http.MethodPost, "/api/fs/upload/check?dest=" + at(missing), `{}`, s.handleFSUploadCheck, missing + " does not exist"},
		{http.MethodPost, "/api/fs/upload/check?dest=" + at(file), `{}`, s.handleFSUploadCheck, file + " is not a directory"},
		{http.MethodPost, "/api/fs/bookmarks", `{"path":"` + missing + `"}`, s.handleFSBookmarks, missing + " does not exist"},
	} {
		w := httptest.NewRecorder()
		c.handle(w, httptest.NewRequest(c.method, c.target, strings.NewReader(c.body)))
		if got := strings.TrimSpace(w.Body.String()); got != c.want {
			t.Errorf("%s %s: %q, want %q", c.method, c.body, got, c.want)
		}
	}
}
