package cmd

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A refusal names the file once and says what is wrong with it.
func TestStoreAddRefusals(t *testing.T) {
	dir := t.TempDir()
	corrupt := filepath.Join(dir, "corrupt.sqf")
	if err := os.WriteFile(corrupt, []byte("bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(dir, "folder.sqf")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		filepath.Join(dir, "missing.sqf"): "not found",
		filepath.Join(dir, "env.img"):     "is not a .sqf",
		folder:                            "is a directory",
		corrupt:                           "cannot read the identity of",
	} {
		cmd := newStoreAddCmd()
		cmd.SetArgs([]string{path, "-l", "user"})
		cmd.SetErr(io.Discard)
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), want) || strings.Count(err.Error(), path) != 1 {
			t.Errorf("%s: err = %v, want %q and the path once", filepath.Base(path), err, want)
		}
	}
}
