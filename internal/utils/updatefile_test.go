package utils

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func appendLine(line string) func([]byte) ([]byte, error) {
	return func(old []byte) ([]byte, error) { return append(old, line+"\n"...), nil }
}

// Writers that start together on a file that is not there yet each keep their change, and leave nothing beside it.
func TestUpdateFileKeepsEveryChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "list")
	const writers = 8
	var wg sync.WaitGroup
	for range writers {
		wg.Go(func() {
			if err := UpdateFile(path, PermFile, appendLine("x")); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	data, err := os.ReadFile(path)
	if err != nil || strings.Count(string(data), "x\n") != writers {
		t.Errorf("content %q, %v; want %d lines", data, err, writers)
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Errorf("left beside the file: %v", entries)
	}
}

// A refused change, or one that changes nothing, leaves an existing file alone and no new one.
func TestUpdateFileWritesNothingWithoutAChange(t *testing.T) {
	refused := errors.New("refused")
	for name, change := range map[string]func([]byte) ([]byte, error){
		"refused": func([]byte) ([]byte, error) { return nil, refused },
		"same":    func(old []byte) ([]byte, error) { return old, nil },
	} {
		dir := t.TempDir()
		missing, existing := filepath.Join(dir, "missing"), filepath.Join(dir, "existing")
		if err := os.WriteFile(existing, []byte("kept"), 0o644); err != nil {
			t.Fatal(err)
		}
		before, _ := os.Stat(existing)
		for _, path := range []string{missing, existing} {
			if err := UpdateFile(path, PermFile, change); err != nil && !errors.Is(err, refused) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if _, err := os.Stat(missing); !os.IsNotExist(err) {
			t.Errorf("%s: a new file was left: %v", name, err)
		}
		if after, err := os.Stat(existing); err != nil || !os.SameFile(before, after) {
			t.Errorf("%s: the file was replaced: %v", name, err)
		}
	}
}

// An existing file's mode is kept within perm, so a private file becomes private again.
func TestUpdateFileMode(t *testing.T) {
	for _, c := range []struct{ mode, perm, want os.FileMode }{
		{0o600, PermFile, 0o600},
		{0o644, PermFile, 0o644},
		{0o644, PermPrivate, 0o600},
	} {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "f")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, c.mode); err != nil {
			t.Fatal(err)
		}
		if err := UpdateFile(path, c.perm, appendLine("x")); err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != c.want {
			t.Errorf("mode %o with perm %o became %v, %v; want %o", c.mode, c.perm, info.Mode().Perm(), err, c.want)
		}
	}
}

// A symlink stays one, and the file it leads to is changed, or created when it is missing.
func TestUpdateFileFollowsASymlink(t *testing.T) {
	t.Run("target there", func(t *testing.T) { updateThroughLink(t, true) })
	t.Run("target missing", func(t *testing.T) { updateThroughLink(t, false) })
}

func updateThroughLink(t *testing.T, there bool) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "target"), filepath.Join(dir, "link")
	if there {
		if err := os.WriteFile(target, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := UpdateFile(link, PermFile, appendLine("x")); err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(link); err != nil || got != target {
		t.Errorf("link = %q, %v", got, err)
	}
	if data, _ := os.ReadFile(target); string(data) != "x\n" {
		t.Errorf("target holds %q", data)
	}
}

// A wait says so once, and ends with its context.
func TestWaitLockOpenFileEndsWithItsContext(t *testing.T) {
	path := lockTarget(t)
	held, err := AcquireFileLock(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close() //nolint:errcheck
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() //nolint:errcheck
	ctx, cancel := context.WithCancel(context.Background())
	waits := 0
	if _, err := WaitLockOpenFile(ctx, f, true, func() { waits++; cancel() }); !errors.Is(err, context.Canceled) || waits != 1 {
		t.Errorf("err = %v after %d notices, want the context's error after 1", err, waits)
	}
}
