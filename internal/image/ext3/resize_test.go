package ext3

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/condatainer/condatainer/internal/image"
)

// blankImage is a sparse ext3 image of 16 MiB, with blocks of 1 KiB so that each 8 MiB is a block group.
func blankImage(t *testing.T) string {
	t.Helper()
	for _, tool := range []string{"mke2fs", "e2fsck", "resize2fs", "tune2fs"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not available")
		}
	}
	path := filepath.Join(t.TempDir(), "env.img")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, 16<<20); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("mke2fs", "-q", "-t", "ext3", "-b", "1024", "-F", path).Run(); err != nil {
		t.Fatal(err)
	}
	return path
}

// swapFallocate makes every reservation fail with errno.
func swapFallocate(t *testing.T, errno syscall.Errno) {
	t.Helper()
	fallocate = func(int, uint32, int64, int64) error { return errno }
	t.Cleanup(func() { fallocate = syscall.Fallocate })
}

// Growing by several block groups puts tables of the filesystem in the part that is zeroed.
func TestResizeGrowsASoundImageWithoutFallocate(t *testing.T) {
	path := blankImage(t)
	swapFallocate(t, syscall.EOPNOTSUPP)
	if err := Resize(context.Background(), path, 64, false); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("e2fsck", "-f", "-n", path).CombinedOutput(); err != nil {
		t.Errorf("the grown image is damaged: %v\n%s", err, out)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Sys().(*syscall.Stat_t).Blocks * 512; got < 48<<20 {
		t.Errorf("%d bytes are on disk, want the added 48 MiB", got)
	}
}

func TestResizeLeavesAnImageItCannotAllocate(t *testing.T) {
	path := blankImage(t)
	swapFallocate(t, syscall.ENOSPC)
	if err := Resize(context.Background(), path, 64, false); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("resize = %v, want ENOSPC", err)
	}
	if info, err := os.Stat(path); err != nil || info.Size() != 16<<20 {
		t.Errorf("the file is %v, %v; want 16 MiB", info.Size(), err)
	}
	if out, err := exec.Command("e2fsck", "-f", "-n", path).CombinedOutput(); err != nil {
		t.Errorf("the image is damaged: %v\n%s", err, out)
	}
}

func TestResizeNeedsTheImageFreeAndReleasesItAfterwards(t *testing.T) {
	path := blankImage(t)

	held, err := image.AcquireLock(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := Resize(context.Background(), path, 32, true); !errors.Is(err, image.ErrInUse) {
		t.Fatalf("resize of an image in use: got %v, want ErrInUse", err)
	}
	if info, _ := os.Stat(path); info.Size() != 16<<20 {
		t.Fatalf("image changed while in use: %d bytes", info.Size())
	}
	held.Close()

	if err := Resize(context.Background(), path, 32, true); err != nil {
		t.Fatal(err)
	}
	stats, err := GetStats(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := stats.TotalBlocks * stats.BlockSize; got != 32<<20 {
		t.Fatalf("filesystem is %d bytes, want %d", got, 32<<20)
	}
	if err := image.CheckAvailable(path, true); err != nil {
		t.Fatalf("lock still held after resize: %v", err)
	}
}
