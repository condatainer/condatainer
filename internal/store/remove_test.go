package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
)

// scan makes removal and collection read artifacts through the fixture.
func (f *fixture) scan(t *testing.T) {
	t.Helper()
	previous := readArtifact
	readArtifact = f.read
	t.Cleanup(func() { readArtifact = previous })
}

// A flat artifact answers to a bare name and belongs to `remove`.
func TestFindEntryRefusesAFlatArtifact(t *testing.T) {
	root := t.TempDir()
	f := newFixture(t)
	f.flat(root, "star/2.7", idA)
	f.scan(t)

	if _, err := FindEntry("star/2.7", query(idA), []string{root}); !errors.Is(err, ErrNotStored) {
		t.Fatalf("err = %v, want ErrNotStored", err)
	}
}

// A store copy of a build that also has the plain name is still an entry.
func TestFindEntryFindsAStoreCopyOfAFlatBuild(t *testing.T) {
	root := t.TempDir()
	f := newFixture(t)
	f.flat(root, "star/2.7", idA)
	stored := f.stored(root, "star/2.7", idA)
	f.scan(t)

	entry, err := FindEntry("star/2.7", query(idA), []string{root})
	if err != nil || entry.Path != stored || entry.Invalid != "" {
		t.Fatalf("entry = %+v, %v, want %s", entry, err, stored)
	}
}

// An entry that cannot be verified is found by its filename, by a shorter or a
// longer digest than the filename holds, and never under another name.
func TestFindEntryFindsAnInvalidEntryByFilename(t *testing.T) {
	root := t.TempDir()
	newFixture(t).scan(t)
	path := storeEntry(t, root, "star--2.7@aaaaaaaaaaaa.sqf", 8)

	for _, digest := range []string{"aa", "aaaaaaaaaaaa", idA} {
		entry, err := FindEntry("star/2.7", IdentityQuery{SHA256: digest}, []string{root})
		if err != nil || entry.Path != path || entry.Invalid == "" || entry.Root != root {
			t.Errorf("%s: entry = %+v, %v", digest, entry, err)
		}
	}
	for name, digest := range map[string]string{"star/2.7": "ab", "star/2.8": "aa"} {
		if _, err := FindEntry(name, IdentityQuery{SHA256: digest}, []string{root}); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s@%s: err = %v, want ErrNotFound", name, digest, err)
		}
	}

	storeEntry(t, root, "star--2.7@aabbbbbbbbbb.sqf", 8)
	if _, err := FindEntry("star/2.7", IdentityQuery{SHA256: "aa"}, []string{root}); !errors.Is(err, ErrAmbiguous) {
		t.Errorf("err = %v, want ErrAmbiguous", err)
	}
}

// A cache record from an earlier read does not vouch for a file about to be
// deleted. The scan still trusts it, and removal and collection read the file.
func TestDeletionIgnoresACachedVerification(t *testing.T) {
	root, err := config.GetWritableImagesDir()
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t)
	path := f.stored(root, "star/2.7", idA)
	t.Cleanup(func() { os.RemoveAll(filepath.Join(root, DirName)) }) //nolint:errcheck
	f.scan(t)
	opts := GCOptions{Dirs: []string{root}, now: later()}

	report, err := GC(opts)
	if err != nil || len(report.Collectable) != 1 {
		t.Fatalf("readable entry: report = %+v, %v, want it collectable", report, err)
	}

	delete(f.artifacts, idA)
	if cached := Scan(ScanOptions{Dirs: []string{root}, Stored: true}); len(cached.Candidates) != 1 {
		t.Fatalf("scan = %+v, want the cached record", cached)
	}
	if entry, err := FindEntry("star/2.7", query(idA), []string{root}); err != nil || entry.Path != path || entry.Invalid == "" {
		t.Errorf("entry = %+v, %v, want it invalid", entry, err)
	}
	opts.Apply = true
	report, err = GC(opts)
	if err != nil || len(report.Collectable) != 0 || len(report.Retained) != 1 || !report.Retained[0].Invalid {
		t.Errorf("report = %+v, %v, want it retained as invalid", report, err)
	}
}

// CheckRemovable deletes nothing, and Remove deletes.
func TestEntryRemove(t *testing.T) {
	path := storeEntry(t, t.TempDir(), "star--2.7@aaaaaaaaaaaa.sqf", 8)
	entry := Entry{Candidate: Candidate{Path: path}}
	if err := entry.CheckRemovable(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("CheckRemovable deleted the entry: %v", err)
	}
	if err := entry.Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("entry survived removal: %v", err)
	}
}

// Clearing the write bit pins an entry against removal.
func TestEntryRemoveRefusesAProtectedEntry(t *testing.T) {
	path := storeEntry(t, t.TempDir(), "star--2.7@aaaaaaaaaaaa.sqf", 8)
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	entry := Entry{Candidate: Candidate{Path: path}}
	for _, err := range []error{entry.CheckRemovable(), entry.Remove()} {
		if !errors.Is(err, image.ErrProtected) {
			t.Errorf("err = %v, want ErrProtected", err)
		}
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("a protected entry was removed: %v", err)
	}
}

// A folder this user cannot write is refused by the check too, not only by the removal.
func TestEntryRemoveRefusesAReadOnlyFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the mode of a folder")
	}
	path := storeEntry(t, t.TempDir(), "star--2.7@aaaaaaaaaaaa.sqf", 8)
	if err := os.Chmod(filepath.Dir(path), 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(filepath.Dir(path), 0o755) //nolint:errcheck
	entry := Entry{Candidate: Candidate{Path: path}}
	for _, err := range []error{entry.CheckRemovable(), entry.Remove()} {
		if !errors.Is(err, ErrFolderReadOnly) {
			t.Errorf("err = %v, want ErrFolderReadOnly", err)
		}
	}
}

// Select keeps what the query can name, and an issue whose path names no entry.
func TestReportSelect(t *testing.T) {
	dir := filepath.Join("/images", DirName)
	report := Report{
		Candidates: []Candidate{{Path: "a", Identity: keyRef("identity-v1", "sha256:"+idA)}, {Path: "b", Identity: keyRef("identity-v1", "sha256:"+idB)}},
		Issues:     []Issue{{Path: filepath.Join(dir, "star--2.7@aaaaaaaaaaaa.sqf")}, {Path: filepath.Join(dir, "star--2.7@bbbbbbbbbbbb.sqf")}, {Path: dir}},
	}
	got := report.Select(IdentityQuery{SHA256: "aaa"})
	if len(got.Candidates) != 1 || got.Candidates[0].Path != "a" {
		t.Errorf("candidates = %+v", got.Candidates)
	}
	if len(got.Issues) != 2 || got.Issues[0] != report.Issues[0] || got.Issues[1] != report.Issues[2] {
		t.Errorf("issues = %+v", got.Issues)
	}
}
