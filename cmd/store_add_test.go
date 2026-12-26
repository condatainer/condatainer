package cmd

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/testenv"
)

// A refusal names the file once and says what is wrong with it.
func TestStoreAddRefusals(t *testing.T) {
	dir := t.TempDir()
	corrupt := filepath.Join(dir, "corrupt.sqf")
	if err := os.WriteFile(corrupt, []byte(testenv.SquashFSHeader), 0o644); err != nil {
		t.Fatal(err)
	}
	text := filepath.Join(dir, "text.sqf")
	if err := os.WriteFile(text, []byte("bad"), 0o644); err != nil {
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
		text:                              "is not SquashFS",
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

// The note is there only while the plain name gives another build, or none.
func TestNameNote(t *testing.T) {
	build := func(path, digest string) store.Candidate {
		return store.Candidate{Name: "star/2.7", Path: path, Identity: meta.KeyRef{SHA256: strings.Repeat(digest, 64)}}
	}
	added, same, other := build("/s/a.sqf", "a"), build("/flat.sqf", "a"), build("/flat.sqf", "b")
	for _, tc := range []struct {
		resolved string
		builds   []store.Candidate
		want     string
	}{
		{"", []store.Candidate{added}, "star/2.7 resolves to no build."},
		{"/flat.sqf", []store.Candidate{added, same}, ""},
		{"/flat.sqf", []store.Candidate{added, other}, "star/2.7 still resolves to star/2.7@bbbbbbbbbbbb."},
		{"/flat.sqf", []store.Candidate{added}, "star/2.7 does not resolve to it."},
	} {
		if got := nameNote(added, tc.resolved, tc.builds); got != tc.want {
			t.Errorf("note = %q, want %q", got, tc.want)
		}
	}
}
