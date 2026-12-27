package server

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// upload posts content as the file name into dest, and sends only the first half of the request when cut is set.
func upload(t *testing.T, dest, name, content string, cut bool) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile(name, filepath.Base(name))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	body := buf.Bytes()
	if cut {
		body = body[:len(body)/2]
	}
	r := httptest.NewRequest(http.MethodPost, "/api/fs/upload?dest="+url.QueryEscape(dest)+"&overwrite=true", bytes.NewReader(body))
	r.Header.Set("Content-Type", mw.FormDataContentType())
	w := httptest.NewRecorder()
	(&srv{}).handleFSUpload(w, r)
	return w
}

// dirNames lists the names in dir, hidden ones too.
func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestUploadCutOffLeavesNoFile(t *testing.T) {
	dest := t.TempDir()
	if w := upload(t, dest, "sub/big.bin", strings.Repeat("x", 4<<20), true); w.Code == http.StatusOK {
		t.Fatal("a cut-off upload was accepted")
	}
	if names := dirNames(t, filepath.Join(dest, "sub")); len(names) != 0 {
		t.Fatalf("left behind: %v", names)
	}
}

func TestUploadCutOffKeepsTheFileItWouldReplace(t *testing.T) {
	dest := t.TempDir()
	file := filepath.Join(dest, "data.txt")
	if err := os.WriteFile(file, []byte("original"), 0o640); err != nil {
		t.Fatal(err)
	}
	if w := upload(t, dest, "data.txt", strings.Repeat("x", 4<<20), true); w.Code == http.StatusOK {
		t.Fatal("a cut-off upload was accepted")
	}
	if got, _ := os.ReadFile(file); string(got) != "original" {
		t.Fatalf("the original holds %d bytes: %.20q", len(got), got)
	}
	if names := dirNames(t, dest); len(names) != 1 {
		t.Fatalf("left behind: %v", names)
	}
}

func TestUploadReplacesThroughALinkAndKeepsTheMode(t *testing.T) {
	dest, elsewhere := t.TempDir(), t.TempDir()
	file, link := filepath.Join(elsewhere, "run.sh"), filepath.Join(dest, "run.sh")
	if err := os.WriteFile(file, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	if w := upload(t, dest, "run.sh", "new", false); w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if got, _ := os.ReadFile(file); string(got) != "new" {
		t.Errorf("the linked file holds %q", got)
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o750 {
		t.Errorf("mode: %v, %v", info.Mode(), err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link was replaced: %v, %v", info.Mode(), err)
	}
}

func TestUploadRefusesAWriteProtectedFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to any file")
	}
	dest := t.TempDir()
	file := filepath.Join(dest, "data.txt")
	if err := os.WriteFile(file, []byte("original"), 0o400); err != nil {
		t.Fatal(err)
	}
	if w := upload(t, dest, "data.txt", "new", false); w.Code == http.StatusOK || !strings.Contains(w.Body.String(), "write-protected") {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if got, _ := os.ReadFile(file); string(got) != "original" {
		t.Fatalf("the file holds %q", got)
	}
}
