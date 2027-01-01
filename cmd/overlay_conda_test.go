package cmd

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestOverlayInitPackagesBlank(t *testing.T) {
	pkgs, _, err := overlayInitPackages("", nil)
	if err != nil || len(pkgs) != 0 {
		t.Fatalf("blank overlay: got %v, %v", pkgs, err)
	}
}

func TestOverlayInitPackagesRejectsMissingFile(t *testing.T) {
	if _, _, err := overlayInitPackages("/path/that/does/not/exist.yml", nil); err == nil {
		t.Fatal("expected an error for a missing environment file")
	}
}

func TestOverlayInitPackagesBindsTheFile(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file, colon, link := filepath.Join(dir, "env.yml"), filepath.Join(dir, "a:b.yml"), filepath.Join(dir, "link.yml")
	for _, path := range []string{file, colon} {
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	bind := func(path string) string { return path + ":" + path + ":ro" }
	for path, want := range map[string][]string{file: {bind(file)}, link: {bind(link), bind(file)}, colon: nil} {
		if _, binds, err := overlayInitPackages(path, nil); err != nil || !slices.Equal(binds, want) {
			t.Errorf("%s: binds = %q, %v, want %q", path, binds, err, want)
		}
	}
}
