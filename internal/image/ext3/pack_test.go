package ext3

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func newStage(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("mke2fs"); err != nil {
		t.Skip("mke2fs not available")
	}
	if _, err := exec.LookPath("debugfs"); err != nil {
		t.Skip("debugfs not available")
	}
	stage := t.TempDir()
	env := filepath.Join(stage, "upper", "cnt_env")
	for _, dir := range []string{env, filepath.Join(stage, "work", "work")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"a", opaqueMarker} {
		if err := os.WriteFile(filepath.Join(env, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return stage
}

func packOpts(path string, sizeMB int) *CreateOptions {
	return &CreateOptions{Path: path, SizeMB: sizeMB, UID: os.Getuid(), GID: os.Getgid(),
		Profile: ProfileSmall, Sparse: true, Quiet: true}
}

func TestPackWritesImageAndLeavesNoPartial(t *testing.T) {
	stage := newStage(t)
	dest := filepath.Join(t.TempDir(), "env.img")
	if err := Pack(context.Background(), stage, packOpts(dest, 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dest); err != nil {
		t.Fatalf("image missing: %v", err)
	}
	if _, err := os.Stat(dest + ".partial"); !os.IsNotExist(err) {
		t.Fatalf("partial file left behind: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stage, "upper", "cnt_env", opaqueMarker)); !os.IsNotExist(err) {
		t.Fatalf("opaque marker not dropped: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stage, "work", "work")); !os.IsNotExist(err) {
		t.Fatalf("work dir not emptied: %v", err)
	}
}

func TestPackRefusesUndersizedImage(t *testing.T) {
	stage := newStage(t)
	big := filepath.Join(stage, "upper", "cnt_env", "big")
	if err := os.WriteFile(big, make([]byte, 4<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "env.img")
	err := Pack(context.Background(), stage, packOpts(dest, 1))
	if !errors.Is(err, ErrTooSmall) {
		t.Fatalf("got %v, want ErrTooSmall", err)
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatalf("image written despite refusal: %v", statErr)
	}
}

func TestPackRefusesWhileAnotherCreateHoldsThePartial(t *testing.T) {
	stage := newStage(t)
	dest := filepath.Join(t.TempDir(), "env.img")
	held, err := lockPartial(context.Background(), dest+".partial")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := Pack(context.Background(), stage, packOpts(dest, 64)); !errors.Is(err, ErrCreateInProgress) {
		t.Fatalf("got %v, want ErrCreateInProgress", err)
	}
}

func TestPackReusesALeftoverPartial(t *testing.T) {
	stage := newStage(t)
	dest := filepath.Join(t.TempDir(), "env.img")
	if err := os.WriteFile(dest+".partial", []byte("half an image"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Pack(context.Background(), stage, packOpts(dest, 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dest + ".partial"); !os.IsNotExist(err) {
		t.Fatalf("partial file left behind: %v", err)
	}
}

func allocatedBytes(t *testing.T, path string) int64 {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		t.Fatal(err)
	}
	return st.Blocks * 512
}

func TestCreateReservesTheImageUnlessSparse(t *testing.T) {
	stage := newStage(t)
	const sizeMB = 128
	for kind, create := range map[string]func(*CreateOptions) error{
		"pack":   func(o *CreateOptions) error { return Pack(context.Background(), stage, o) },
		"direct": func(o *CreateOptions) error { return CreateDirectly(context.Background(), o) },
	} {
		for _, sparse := range []bool{false, true} {
			opts := packOpts(filepath.Join(t.TempDir(), "env.img"), sizeMB)
			opts.Sparse = sparse
			if err := create(opts); err != nil {
				t.Fatalf("%s, sparse %v: %v", kind, sparse, err)
			}
			if got := allocatedBytes(t, opts.Path); (got < sizeMB<<20) != sparse {
				t.Errorf("%s, sparse %v: %d bytes on disk of %d", kind, sparse, got, sizeMB<<20)
			}
		}
	}
}

func TestAllocateWritesZerosAfterTheDataWithoutFallocate(t *testing.T) {
	swapFallocate(t, syscall.EOPNOTSUPP)
	path := filepath.Join(t.TempDir(), "env.img")
	data := bytes.Repeat([]byte("x"), 1<<20)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, 8<<20); err != nil {
		t.Fatal(err)
	}
	if err := AllocateOverlay(context.Background(), path, 8, int64(len(data))); err != nil {
		t.Fatal(err)
	}
	if got := allocatedBytes(t, path); got < 8<<20 {
		t.Errorf("%d bytes on disk, want %d", got, 8<<20)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, append(data, make([]byte, 7<<20)...)) {
		t.Error("the file is not its data followed by zeros")
	}
}

func TestCreateFailsAndLeavesNothingWhenSpaceCannotBeReserved(t *testing.T) {
	stage := newStage(t)
	for when, refuse := range map[string]func(*testing.T){
		"before mke2fs": func(t *testing.T) { swapFallocate(t, syscall.ENOSPC) },
		"after mke2fs":  failSecondFallocate,
	} {
		for kind, create := range map[string]func(*CreateOptions) error{
			"pack":   func(o *CreateOptions) error { return Pack(context.Background(), stage, o) },
			"direct": func(o *CreateOptions) error { return CreateDirectly(context.Background(), o) },
		} {
			refuse(t)
			dir := t.TempDir()
			opts := packOpts(filepath.Join(dir, "env.img"), 64)
			opts.Sparse = false
			if err := create(opts); !errors.Is(err, syscall.ENOSPC) {
				t.Errorf("%s, %s: got %v, want ENOSPC", kind, when, err)
			}
			if left, err := os.ReadDir(dir); err != nil || len(left) > 0 {
				t.Errorf("%s, %s: left behind %v, %v", kind, when, left, err)
			}
		}
	}
}
