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
