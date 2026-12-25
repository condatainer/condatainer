package container

import (
	"os"
	"path/filepath"
	"testing"
)

// Every overlay that is not there is in one list, as it was given, and one that is there is not.
func TestResolveOverlayPathsListsMissing(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile(filepath.Join(dir, "here.sqf"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := ResolveOverlayPaths([]string{"samtools/1.22", "here.sqf", "gone.sqf:ro", "env.img"})
	want := "missing overlays:\n  - samtools/1.22\n  - gone.sqf\n  - env.img"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

// A relative .sif is a path, not a catalog name, and must resolve rather than
// fall through to ParseDep.
func TestResolveOverlayPathsRelativeSif(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	InvalidateInstalledOverlaysCache()
	t.Cleanup(InvalidateInstalledOverlaysCache)

	sifPath := filepath.Join(dir, "alpine.sif")
	if err := os.WriteFile(sifPath, []byte("not a real sif, just a stat target"), 0o644); err != nil {
		t.Fatal(err)
	}

	resolved, err := ResolveOverlayPaths([]string{"alpine.sif"})
	if err != nil {
		t.Fatalf("ResolveOverlayPaths: %v", err)
	}
	if len(resolved) != 1 || resolved[0] != sifPath {
		t.Errorf("resolved = %v, want [%s]", resolved, sifPath)
	}
}

// A missing .img that pairs with a snapshot names it, and the read-only .sqf is not mounted in its place.
func TestResolveOverlayPathsMissingImgWithSnapshot(t *testing.T) {
	requireSquashfsTools(t)
	t.Setenv("USER", "alice")
	dir := t.TempDir()
	packRuntimeSqf(t, filepath.Join(dir, "env.sqf"), envRuntime())
	img := filepath.Join(dir, "env-alice.img")

	_, err := ResolveOverlayPaths([]string{img})
	want := "missing overlays:\n  - " + img + "  (its snapshot env.sqf exists)"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}
