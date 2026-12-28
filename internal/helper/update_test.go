package helper

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/catalog"
)

// A directory source offers the files in helpers/, with no index to write.
func TestReadHelperIndexScansDirectorySource(t *testing.T) {
	src := t.TempDir()
	for name, body := range map[string]string{
		"helpers/svc":       "#!/bin/bash\n#DESC: a service ## note\n",
		"helpers/.hidden":   "x",
		"helpers/sub/inner": "x",
		"recipes/foo":       "#DESC:x\n",
	} {
		path := filepath.Join(src, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cat, err := catalog.Open(t.Context(), []catalog.Spec{{Name: "lab", Base: src}}, catalog.Cache{})
	if err != nil {
		t.Fatal(err)
	}

	got, err := readHelperIndex(t.Context(), cat, cat[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["svc"].Path != "helpers/svc" {
		t.Errorf("helpers = %+v, want only svc at helpers/svc", got)
	}
	sum := sha256.Sum256([]byte("#!/bin/bash\n#DESC: a service ## note\n"))
	if e := got["svc"]; e.Description != "a service" || e.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("svc = %+v, want its description and the hash of its bytes", e)
	}

	if err := os.RemoveAll(filepath.Join(src, "helpers")); err != nil {
		t.Fatal(err)
	}
	if got, err := readHelperIndex(t.Context(), cat, cat[0]); err != nil || len(got) != 0 {
		t.Errorf("without helpers/: %+v, %v, want none and no error", got, err)
	}
}

func TestHelperIndexEntryNeedsAHash(t *testing.T) {
	good := `{"schema_version": 1, "helpers": {"a": {"path": "helpers/a", "sha256": "ab"}}}`
	if got, err := decodeHelperIndex([]byte(good)); err != nil || got["a"].SHA256 != "ab" || got["a"].Description != "" {
		t.Errorf("an entry with no description: %+v, %v", got, err)
	}
	bad := `{"schema_version": 1, "helpers": {"a": {"path": "helpers/a", "sha256": "ab"}, "b": {"path": "helpers/b"}}}`
	if _, err := decodeHelperIndex([]byte(bad)); !errors.Is(err, ErrIndexEntry) || !strings.Contains(err.Error(), `"b"`) {
		t.Errorf("an entry with no sha256: %v", err)
	}
}

// The name of a helper becomes a file name, so one that is a path is refused.
func TestHelperIndexNameIsAFileName(t *testing.T) {
	for _, name := range []string{"../x", "a/b", "/x", "..", ".hidden", ""} {
		doc := fmt.Sprintf(`{"schema_version":1,"helpers":{%q:{"path":"helpers/x","sha256":"00"}}}`, name)
		if _, err := decodeHelperIndex([]byte(doc)); !errors.Is(err, ErrIndexEntry) {
			t.Errorf("%q: err = %v, want ErrIndexEntry", name, err)
		}
	}
}

func TestAHelperThatCannotBeReadIsLeftOut(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "helpers")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "good"), []byte("#!/bin/bash\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("nowhere", filepath.Join(dir, "gone")); err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Open(t.Context(), []catalog.Spec{{Name: "local", Base: root}}, catalog.Cache{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := readHelperIndex(t.Context(), cat, cat[0])
	if _, ok := got["good"]; err != nil || len(got) != 1 || !ok {
		t.Errorf("helpers = %v, %v; want good alone", got, err)
	}
}

// A script that is replaced keeps its old content for whoever has it open, and one that is protected is refused.
func TestWriteExecutableReplacesInOneStep(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tool")
	if err := writeExecutable(path, []byte("old script")); err != nil {
		t.Fatal(err)
	}
	running, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer running.Close()
	if err := writeExecutable(path, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if data, _ := io.ReadAll(running); string(data) != "old script" {
		t.Errorf("the open script became %q", data)
	}
	data, _ := os.ReadFile(path)
	if info, err := os.Stat(path); err != nil || string(data) != "new" || info.Mode().Perm()&0o100 == 0 {
		t.Errorf("the script is %q, %v, %v", data, info.Mode(), err)
	}
	if err := os.Chmod(path, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := writeExecutable(path, []byte("newer")); os.Getuid() != 0 && err == nil {
		t.Error("a protected script was replaced")
	}
}
