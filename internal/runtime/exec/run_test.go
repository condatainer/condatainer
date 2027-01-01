package exec

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/runtime/apptainer"
)

// standInPlan is a plan that runs script in place of apptainer and locks one image, whose path it returns.
func standInPlan(t *testing.T, script string) (*Plan, string) {
	t.Helper()
	dir := t.TempDir()
	bin, img := filepath.Join(dir, "apptainer"), filepath.Join(dir, "app.sqf")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(img, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	return &Plan{
		Options:     Options{BaseImage: img, Command: []string{"true"}},
		ExecOptions: &apptainer.ExecOptions{Bin: apptainer.Bin{Path: bin}},
		LockPaths:   []string{img},
	}, img
}

// readLocked reports whether another holder has a lock on path that refuses a writer. It takes no lock itself.
func readLocked(t *testing.T, path string) bool {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	probe := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart}
	if err := unix.FcntlFlock(f.Fd(), unix.F_OFD_GETLK, &probe); err != nil {
		t.Fatal(err)
	}
	return probe.Type != unix.F_UNLCK
}

func TestRunPreparedHoldsTheReadLocksWhileTheContainerRuns(t *testing.T) {
	stop := filepath.Join(t.TempDir(), "stop")
	plan, img := standInPlan(t, "while [ ! -e '"+stop+"' ]; do sleep 0.02; done")

	done := make(chan error, 1)
	go func() { done <- RunPrepared(context.Background(), plan, IO{}) }()

	held := false
	for deadline := time.Now().Add(10 * time.Second); !held && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		held = readLocked(t, img)
	}
	if err := os.WriteFile(stop, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("RunPrepared: %v", err)
	}
	if !held {
		t.Error("the image was not locked while the container ran")
	}
	if readLocked(t, img) {
		t.Error("the image is still locked after the container ended")
	}
}

func TestRunPreparedStopsTheContainerWhenALockFails(t *testing.T) {
	plan, img := standInPlan(t, "exec sleep 30")
	writer, err := image.AcquireLock(img, true)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	start := time.Now()
	if err := RunPrepared(context.Background(), plan, IO{}); !errors.Is(err, image.ErrInUse) {
		t.Errorf("err = %v, want ErrInUse", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("the container ran for %v after the lock failed", took)
	}
}

// An isolated launch drops the binds the environment carries, and any other launch keeps them.
func TestPrepareDropsInheritedBindsWhenIsolated(t *testing.T) {
	base := filepath.Join(withImageDir(t), "ubuntu24--base.sqf")
	if err := os.WriteFile(base, []byte("SQF"), 0o644); err != nil {
		t.Fatal(err)
	}
	libexecDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(libexecDir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"apptainer", "micromamba"} {
		if err := os.WriteFile(filepath.Join(libexecDir, "bin", name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CNT_LIBEXEC", libexecDir)

	for _, isolated := range []bool{true, false} {
		plan, err := Prepare(context.Background(), Options{Isolated: isolated, Workdir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		if got := plan.ExecOptions.NoInheritedBinds; got != isolated {
			t.Errorf("isolated=%v: NoInheritedBinds = %v", isolated, got)
		}
		plan.Close()
	}
}

func TestMountsReadOnlyImg(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		args []string
		want bool
	}{
		{nil, false},
		{[]string{"/a/app.sqf:ro", "/a/env.sqf:ro"}, false},
		{[]string{"/a/env.sqf:ro", "/a/env.img"}, false},
		{[]string{"/a/env.sqf:ro", "/a/env.img:ro"}, true},
		{[]string{dir + ":ro"}, true},
		{[]string{dir}, false},
	} {
		if got := mountsReadOnlyImg(c.args); got != c.want {
			t.Errorf("mountsReadOnlyImg(%q) = %v, want %v", c.args, got, c.want)
		}
	}
}
