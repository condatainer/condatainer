package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	artifactcache "github.com/condatainer/condatainer/internal/artifact/cache"
	"github.com/condatainer/condatainer/internal/artifact/compare"
	"github.com/condatainer/condatainer/internal/image"
)

func TestScanVerifiesAddressAndResolveDetectsAmbiguity(t *testing.T) {
	root := t.TempDir()
	storeDir := filepath.Join(root, DirName)
	if err := os.Mkdir(storeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	a := strings.Repeat("a", 64)
	b := "aaaaaaaaaaaa" + strings.Repeat("b", 52)
	paths := map[string]compare.Artifact{}
	add := func(path, name, identity string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("fixture"), 0o644); err != nil {
			t.Fatal(err)
		}
		paths[path] = compare.Artifact{
			Name: name, IdentityScheme: "script-identity-v1", Identity: "sha256:" + identity,
			EquivScheme: "script-equiv-v1", Equiv: "sha256:" + strings.Repeat("e", 64),
		}
	}
	flat := filepath.Join(root, "star--2.7.sqf")
	storedA := filepath.Join(storeDir, "star--2.7@aaaaaaaaaaaa.sqf")
	storedB := filepath.Join(storeDir, "star--2.7@aaaaaaaaaaaab.sqf")
	bad := filepath.Join(storeDir, "star--2.7@cccccccccccc.sqf")
	add(flat, "star/2.7", a)
	add(storedA, "star/2.7", a)
	add(storedB, "star/2.7", b)
	add(bad, "star/2.7", a)

	read := func(path string) (compare.Artifact, error) {
		artifact, ok := paths[path]
		if !ok {
			return compare.Artifact{}, errors.New("missing fixture")
		}
		return artifact, nil
	}
	report := scan(ScanOptions{Dirs: []string{root}, Name: "star/2.7"}, read, nil)
	if len(report.Candidates) != 3 || len(report.Issues) != 1 {
		t.Fatalf("scan got %d candidates and %d issues: %#v", len(report.Candidates), len(report.Issues), report)
	}
	if report.Candidates[0].Layout != LayoutFlat || report.Candidates[0].Path != flat {
		t.Fatalf("flat candidate did not retain priority: %#v", report.Candidates[0])
	}

	candidate, err := ResolveIdentityIn("star/2.7", IdentityQuery{SHA256: strings.Repeat("a", 64)}, report)
	if err != nil || candidate.Path != flat {
		t.Fatalf("exact duplicate resolution = %#v, %v", candidate, err)
	}
	if _, err := ResolveIdentityIn("star/2.7", IdentityQuery{SHA256: "aaaaaaaaaaaa"}, report); !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("prefix resolution error = %v", err)
	}
}

func TestScanUsesVerifiedFingerprintCache(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "star--2.7.sqf")
	if err := os.WriteFile(path, []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	cache := artifactcache.New(func() string { return "" })
	reads := 0
	read := func(string) (compare.Artifact, error) {
		reads++
		return compare.Artifact{
			Name: "star/2.7", IdentityScheme: "script-identity-v1", Identity: "sha256:" + strings.Repeat("a", 64),
			EquivScheme: "script-equiv-v1", Equiv: "sha256:" + strings.Repeat("e", 64),
		}, nil
	}
	opts := ScanOptions{Dirs: []string{root}, Name: "star/2.7", Flat: true}
	if got := scan(opts, read, cache); len(got.Candidates) != 1 || reads != 1 {
		t.Fatalf("cold scan = %#v, reads = %d", got, reads)
	}
	if got := scan(opts, read, cache); len(got.Candidates) != 1 || reads != 1 {
		t.Fatalf("warm scan = %#v, reads = %d; wanted cached keys", got, reads)
	}
	if got := scan(opts, read, nil); len(got.Candidates) != 1 || reads != 2 {
		t.Fatalf("uncached validation scan = %#v, reads = %d; wanted regenerated keys", got, reads)
	}
}

// Images are read at once, and the report keeps the order of the files.
func TestScanKeepsOrderWhenReadsOverlap(t *testing.T) {
	root := t.TempDir()
	const files = 3 * scanLimit
	for i := range files {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("tool--%02d.sqf", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	overlap := make(chan struct{})
	var running atomic.Int32
	read := func(path string) (compare.Artifact, error) {
		if running.Add(1) == 2 {
			close(overlap)
		}
		select {
		case <-overlap:
		case <-time.After(10 * time.Second):
			t.Error("reads did not overlap")
		}
		name := image.DecodeArtifactName(strings.TrimSuffix(filepath.Base(path), ".sqf"))
		return transactionArtifact(name, strings.Repeat("a", 64)), nil
	}
	cache := artifactcache.New(func() string { return "" }).NewBatch()
	report := scan(ScanOptions{Dirs: []string{root}}, read, cache)
	if len(report.Candidates) != files {
		t.Fatalf("%d candidates, %d issues, want %d candidates", len(report.Candidates), len(report.Issues), files)
	}
	for i, candidate := range report.Candidates {
		if want := fmt.Sprintf("tool/%02d", i); candidate.Name != want {
			t.Errorf("candidate %d is %s, want %s", i, candidate.Name, want)
		}
	}
}
