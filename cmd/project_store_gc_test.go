package cmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/project/projecttest"
	"github.com/condatainer/condatainer/internal/store"
)

// keepBuild puts a build holding content into the project's own store, and returns its file.
func keepBuild(t *testing.T, root, content string) string {
	t.Helper()
	scratch := filepath.Join(t.TempDir(), "env.sqf")
	manifest := projecttest.WriteEnv(t, scratch, content)
	name, err := store.Filename(manifest.Name, manifest.Keys.Identity, store.DefaultPrefixChars)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(lock.ImagesPath(root), store.DirName, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(scratch, path); err != nil {
		t.Fatal(err)
	}
	return path
}

// A collection removes the builds nothing pins, and with --git-history keeps what an earlier commit pins.
func TestProjectStoreGC(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		args = append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git: %v\n%s", err, out)
		}
	}
	earlier, current, unused := keepBuild(t, root, "earlier"), keepBuild(t, root, "current"), keepBuild(t, root, "unused")
	projecttest.PinEnv(t, root, "env.sqf", "earlier")
	git("init", "-q")
	git("add", filepath.Join(lock.DirName, lock.FileName))
	git("commit", "-q", "-m", "lock")
	projecttest.PinEnv(t, root, "env.sqf", "current")

	removes := func(gitHistory bool) map[string]bool {
		t.Helper()
		found, err := unusedBuilds(context.Background(), root, gitHistory)
		if err != nil {
			t.Fatal(err)
		}
		paths := map[string]bool{}
		for _, build := range found.remove {
			paths[build.Path] = true
		}
		return paths
	}
	if got := removes(false); got[current] || !got[earlier] || !got[unused] {
		t.Errorf("removes %v", got)
	}
	if got := removes(true); got[current] || got[earlier] || !got[unused] {
		t.Errorf("with history, removes %v", got)
	}

	found, err := unusedBuilds(context.Background(), root, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := removeBuilds(found.remove); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{current: true, earlier: false, unused: false} {
		if _, err := os.Stat(path); (err == nil) != want {
			t.Errorf("%s exists = %t, want %t", filepath.Base(path), err == nil, want)
		}
	}
}

// A project that pins nothing names no build to keep, so nothing is removed.
func TestProjectStoreGCRefusesAProjectWithNoPins(t *testing.T) {
	root := projectRootDir(t)
	if _, err := unusedBuilds(context.Background(), root, false); err == nil {
		t.Error("an empty lock was accepted")
	}
}
