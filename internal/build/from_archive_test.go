package build

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/build/archive"
	"github.com/condatainer/condatainer/internal/config"
)

// appTarGz is an archive that holds the named scripts in one folder.
func appTarGz(t *testing.T, names ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	w := tar.NewWriter(z)
	body := "#!/bin/sh\n"
	for _, name := range names {
		if err := w.WriteHeader(&tar.Header{Name: "top/" + name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(w.Close(), z.Close()); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// scratchLeft is what OpenArchive left in the scratch directory.
func scratchLeft(t *testing.T) []string {
	t.Helper()
	left, err := filepath.Glob(filepath.Join(config.GetTmpDir(), "cnt-from-*"))
	if err != nil {
		t.Fatal(err)
	}
	return left
}

// A link is fetched once, and the build takes the file that was inspected.
func TestOpenArchiveFetchesALinkOnce(t *testing.T) {
	t.Setenv("CNT_TMPDIR", t.TempDir())
	data, hits := appTarGz(t, "app", "node"), 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.Write(data) //nolint:errcheck
	}))
	defer srv.Close()

	for query, wants := range map[string]string{
		"":             "url=" + srv.URL + "/app-1.2.tar.gz\n",
		"?token=S3CRE": "prompt='Link or path of app-1.2.tar.gz'\n",
	} {
		hits = 0
		a, err := OpenArchive(t.Context(), srv.URL+"/app-1.2.tar.gz"+query, "app/1.2", nil)
		if err != nil {
			t.Fatal(err)
		}
		text, err := os.ReadFile(a.Recipe)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(text), wants) || strings.Contains(string(text), "S3CRE") || !strings.Contains(string(text), "#DESC: app 1.2\n") {
			t.Errorf("recipe has no %q:\n%s", wants, text)
		}
		if !slices.Equal(a.Programs, []string{"app", "node"}) {
			t.Errorf("Programs = %q", a.Programs)
		}

		ctx := a.Context(t.Context())
		dir := t.TempDir()
		bo, err := FromExternalSource(ctx, filepath.Join(dir, "app--1.2"), a.Recipe, false, dir, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := bo.fetchDeclaredInputs(ctx); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(filepath.Join(bo.inputDir(), archive.Input, bo.inputFiles[archive.Input])); err != nil || !bytes.Equal(got, data) || hits != 1 {
			t.Errorf("the build has %d bytes after %d fetches, %v", len(got), hits, err)
		}
		a.Close()
		if left := scratchLeft(t); len(left) > 0 {
			t.Errorf("Close left %q", left)
		}
	}
}

// A file is read where it is, and stays there.
func TestOpenArchiveLeavesALocalFile(t *testing.T) {
	t.Setenv("CNT_TMPDIR", t.TempDir())
	path := filepath.Join(t.TempDir(), "app.tar.gz")
	if err := os.WriteFile(path, appTarGz(t, "app", "node"), 0o644); err != nil {
		t.Fatal(err)
	}
	a, err := OpenArchive(t.Context(), path, "/x/y/app/1.2", []string{"a*"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.Programs, []string{"app"}) {
		t.Errorf("Programs = %q", a.Programs)
	}
	a.Close()
	if _, err := os.Stat(path); err != nil {
		t.Error(err)
	}
}

func TestOpenArchiveRefuses(t *testing.T) {
	t.Setenv("CNT_TMPDIR", t.TempDir())
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path == "/gone.tar.gz" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte("<!DOCTYPE html><html>")) //nolint:errcheck
	}))
	defer srv.Close()

	for source, tc := range map[string]struct {
		want error
		hits int
	}{
		"https://github.com/coder/code-server": {ErrProjectLink, 0},
		srv.URL + "/app-darwin-arm64.tar.gz":   {archive.ErrSystem, 0},
		srv.URL + "/app-linux-riscv64.tar.gz":  {archive.ErrCPU, 0},
		srv.URL + "/login.tar.gz?token=S3CRE":  {archive.ErrNotApp, 1},
		srv.URL + "/gone.tar.gz?token=S3CRE":   {nil, 1},
	} {
		hits = 0
		_, err := OpenArchive(t.Context(), source, "app/1.2", nil)
		if err == nil || tc.want != nil && !errors.Is(err, tc.want) || hits != tc.hits {
			t.Errorf("%s: %v after %d requests, want %v after %d", source, err, hits, tc.want, tc.hits)
		}
		if err != nil && strings.Contains(err.Error(), "S3CRE") {
			t.Errorf("the error holds the token: %v", err)
		}
	}
	if left := scratchLeft(t); len(left) > 0 {
		t.Errorf("a refusal left %q", left)
	}
}
