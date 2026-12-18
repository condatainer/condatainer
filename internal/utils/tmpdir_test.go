package utils

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureTmpSubdir_WorldWritableParentIsPrivate(t *testing.T) {
	withUmask(t, 0022)

	parent := t.TempDir()
	if err := os.Chmod(parent, 0777); err != nil { // o+w, like /tmp
		t.Fatalf("chmod parent: %v", err)
	}
	leaf := filepath.Join(parent, "cnt-user")
	if err := EnsureTmpSubdir(leaf); err != nil {
		t.Fatalf("EnsureTmpSubdir: %v", err)
	}
	if mode := statMode(t, leaf); mode != 0700 {
		t.Errorf("leaf under world-writable parent = %o, want 0700", mode)
	}
}

func TestEnsureTmpSubdir_SharedParentInheritsGroupWrite(t *testing.T) {
	withUmask(t, 0022)

	parent := t.TempDir()
	if err := os.Chmod(parent, 0775); err != nil { // group-writable, not world-writable
		t.Fatalf("chmod parent: %v", err)
	}
	leaf := filepath.Join(parent, "cnt-user")
	if err := EnsureTmpSubdir(leaf); err != nil {
		t.Fatalf("EnsureTmpSubdir: %v", err)
	}
	if mode := statMode(t, leaf); mode != 0775 {
		t.Errorf("leaf under shared parent = %o, want 0775", mode)
	}
}

func TestEnsureTmpSubdir_PrivateParentKeepsUmaskDefault(t *testing.T) {
	withUmask(t, 0022)

	parent := t.TempDir()
	if err := os.Chmod(parent, 0755); err != nil { // neither group- nor world-writable
		t.Fatalf("chmod parent: %v", err)
	}
	leaf := filepath.Join(parent, "cnt-user")
	if err := EnsureTmpSubdir(leaf); err != nil {
		t.Fatalf("EnsureTmpSubdir: %v", err)
	}
	if mode := statMode(t, leaf); mode != 0755 {
		t.Errorf("leaf under private parent = %o, want 0755", mode)
	}
}

func TestEnsurePrivateDir(t *testing.T) {
	withUmask(t, 0002)

	t.Run("a missing directory is made 0700", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "missing-parent", "cnt-user")
		if err := EnsurePrivateDir(dir); err != nil {
			t.Fatal(err)
		}
		if mode := statMode(t, dir); mode != 0700 {
			t.Errorf("mode = %o, want 0700", mode)
		}
	})

	t.Run("a wider directory of the user's is set to 0700", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "cnt-user")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := EnsurePrivateDir(dir); err != nil {
			t.Fatal(err)
		}
		if mode := statMode(t, dir); mode != 0700 {
			t.Errorf("mode = %o, want 0700", mode)
		}
	})

	t.Run("a link or a file is refused", func(t *testing.T) {
		base := t.TempDir()
		target := filepath.Join(base, "target")
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(base, "link")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(base, "file")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{link, file} {
			if err := EnsurePrivateDir(p); !errors.Is(err, ErrTmpDirNotOwned) {
				t.Errorf("EnsurePrivateDir(%s) = %v, want ErrTmpDirNotOwned", filepath.Base(p), err)
			}
		}
	})
}
