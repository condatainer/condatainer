package squashfs

import (
	"bytes"
	"context"
	"errors"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/image/tool"
)

func TestDamagedArchiveIsCorrupt(t *testing.T) {
	if _, err := unsquashfsBin(); err != nil {
		t.Skip("unsquashfs not available")
	}
	mksquashfs, err := exec.LookPath("mksquashfs")
	if err != nil {
		t.Skip("mksquashfs not available")
	}
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	if err := os.Mkdir(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	// Half random and half zero, so each block is stored compressed.
	content := make([]byte, 512<<10)
	for i := 0; i < len(content); i += 1024 {
		rand.New(rand.NewSource(int64(i))).Read(content[i : i+512])
	}
	if err := os.WriteFile(filepath.Join(tree, "data"), content, 0o644); err != nil {
		t.Fatal(err)
	}
	good := filepath.Join(dir, "good.sqf")
	if out, err := exec.Command(mksquashfs, tree, good, "-quiet", "-no-progress").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if err := ReadAll(context.Background(), good); err != nil {
		t.Errorf("a good archive: %v", err)
	}
	t.Setenv("CNT_TMPDIR", t.TempDir())
	t.Setenv("TMPDIR", filepath.Join(dir, "gone"))
	bin, _ := unsquashfsBin()
	if got, err := catExtractFile(bin, good, "data", 0); err != nil || !bytes.Equal(got, content) {
		t.Errorf("a file extracted with TMPDIR gone: %d bytes, %v", len(got), err)
	}

	archive, err := os.ReadFile(good)
	if err != nil {
		t.Fatal(err)
	}
	overwritten := bytes.Clone(archive)
	copy(overwritten[4096:], bytes.Repeat([]byte("X"), 4096))
	for name, data := range map[string][]byte{"cut": archive[:len(archive)/2], "overwritten": overwritten} {
		path := filepath.Join(dir, name+".sqf")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := ReadAll(context.Background(), path); !errors.Is(err, tool.ErrCorrupt) {
			t.Errorf("%s: ReadAll = %v, want ErrCorrupt", name, err)
		}
		if _, err := CatFile(path, "data", 0); !errors.Is(err, tool.ErrCorrupt) {
			t.Errorf("%s: CatFile = %v, want ErrCorrupt", name, err)
		}
	}
}

// A run of unsquashfs that failed says nothing about what the image holds, even when it left part of a directory behind.
func TestFailedReadIsNotAMissingFile(t *testing.T) {
	dir := t.TempDir()
	failing := filepath.Join(dir, "unsquashfs")
	script := `#!/bin/sh
while [ $# -gt 0 ]; do [ "$1" = -d ] && mkdir -p "$2/.cnt"; shift; done
echo "FATAL ERROR: Failed to create thread" >&2
exit 1
`
	if err := os.WriteFile(failing, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	image := filepath.Join(dir, "image.sqf")
	if err := os.WriteFile(image, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	real := unsquashfsBin
	unsquashfsBin = func() (string, error) { return failing, nil }
	t.Cleanup(func() { unsquashfsBin = real })

	_, catErr := CatFile(image, ".cnt/runtime.json", 0)
	extractErr := ExtractDir(image, ".cnt", filepath.Join(dir, "out"), 0)
	for name, err := range map[string]error{"CatFile": catErr, "ExtractDir": extractErr} {
		if !errors.Is(err, tool.ErrUnreadable) || errors.Is(err, tool.ErrFileNotFound) {
			t.Errorf("%s = %v, want ErrUnreadable", name, err)
		}
	}
}
