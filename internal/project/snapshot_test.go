package project

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/project/projecttest"
)

// The env.sqf under a writable .img answers to its pin, whether or not the .img exists.
func TestResolveSnapshot(t *testing.T) {
	t.Setenv("USER", "alice")
	root := projectRoot(t)
	sqf, img := filepath.Join(root, "env.sqf"), filepath.Join(root, "env-alice.img")
	resolve := func() *Resolution {
		t.Helper()
		standing, err := StandingAt(root)
		if err != nil {
			t.Fatal(err)
		}
		resolution, err := standing.ResolveSnapshot(context.Background(), img)
		if err != nil {
			t.Fatal(err)
		}
		return resolution
	}

	projecttest.PinEnv(t, root, "env.sqf", "one")
	if r := resolve(); r == nil || !r.Complete() || r.Mounts[0].Path != sqf || r.Mounts[0].Identity == "" {
		t.Errorf("matching = %+v, want the pinned mount", r)
	}
	projecttest.WriteEnv(t, sqf, "two")
	if r := resolve(); r == nil || len(r.Unresolved) != 1 || r.Unresolved[0].Changed != "env.sqf" {
		t.Errorf("changed = %+v, want it unresolved as changed", r)
	}
	if err := os.Remove(sqf); err != nil {
		t.Fatal(err)
	}
	if r := resolve(); r == nil || len(r.Unresolved) != 1 || r.Unresolved[0].Restorable || !r.Unresolved[0].Unrestorable {
		t.Errorf("missing = %+v, want it unresolved, with no registry to restore it from", r)
	}
}

// A snapshot the lock records no registry for is never offered to restore, and one with a registry is.
func TestRestoreIsNamedOnlyForASnapshotWithARegistry(t *testing.T) {
	root := projectRoot(t)
	projecttest.PinEnv(t, root, "env.sqf", "one")
	refusal := func() string {
		t.Helper()
		standing, err := StandingAt(root)
		if err != nil {
			t.Fatal(err)
		}
		resolution, err := standing.ResolveSnapshot(context.Background(), filepath.Join(root, "env.img"))
		if err != nil || resolution == nil || resolution.Refusal() == nil {
			t.Fatalf("resolution = %+v, err = %v, want a refusal", resolution, err)
		}
		return resolution.Refusal().Error()
	}
	publish := func() {
		t.Helper()
		l, err := lock.Load(root)
		if err != nil {
			t.Fatal(err)
		}
		for _, artifact := range l.Pins[lock.PathPrefix+"env.sqf"].Paths() {
			if err := l.AddRemote(artifact, lock.Remote{Repository: "ghcr.io/lab/cnt", ManifestDigest: "sha256:" + strings.Repeat("a", 64)}); err != nil {
				t.Fatal(err)
			}
		}
		if err := lock.Publish(root, l); err != nil {
			t.Fatal(err)
		}
	}

	projecttest.WriteEnv(t, filepath.Join(root, "env.sqf"), "two")
	if got := refusal(); !strings.Contains(got, "project pin") || strings.Contains(got, "project restore") {
		t.Errorf("changed, no registry: %s", got)
	}
	if err := os.Remove(filepath.Join(root, "env.sqf")); err != nil {
		t.Fatal(err)
	}
	if got := refusal(); !strings.Contains(got, "cannot be restored") || strings.Contains(got, "project restore") {
		t.Errorf("missing, no registry: %s", got)
	}
	publish()
	if got := refusal(); !strings.Contains(got, "project restore") || strings.Contains(got, "cannot be restored") {
		t.Errorf("missing, with a registry: %s", got)
	}

	// Restore skips what it cannot supply, so it is named for the rest.
	projecttest.PinEnv(t, root, "lost.sqf", "three")
	if err := os.Remove(filepath.Join(root, "lost.sqf")); err != nil {
		t.Fatal(err)
	}
	standing, err := StandingAt(root)
	if err != nil {
		t.Fatal(err)
	}
	_, err = standing.ResolveNames(context.Background(), root, []string{filepath.Join(root, "env.sqf"), filepath.Join(root, "lost.sqf")})
	if err == nil || !strings.Contains(err.Error(), "project restore") || !strings.Contains(err.Error(), "cannot be restored") {
		t.Errorf("one restorable and one not: %v", err)
	}
}

// With no pin, a snapshot that is there is mounted unpinned, and with none there is nothing to answer.
func TestResolveSnapshotWithNoPin(t *testing.T) {
	root := projectRoot(t)
	if err := os.WriteFile(filepath.Join(root, "other.sqf"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	projecttest.PinEnv(t, root, "pinned.sqf", "one")
	standing, err := StandingAt(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, img := range []string{"env.img", "other.img"} {
		if r, err := standing.ResolveSnapshot(context.Background(), filepath.Join(root, img)); r != nil || err != nil {
			t.Errorf("%s: resolution = %+v, err = %v, want nothing", img, r, err)
		}
	}
	projecttest.WriteEnv(t, filepath.Join(root, "env.sqf"), "one")
	r, err := standing.ResolveSnapshot(context.Background(), filepath.Join(root, "env.img"))
	if err != nil || r == nil || !r.Complete() || !r.Mounts[0].Unpinned {
		t.Errorf("unpinned = %+v, err = %v, want an unpinned mount", r, err)
	}
}
