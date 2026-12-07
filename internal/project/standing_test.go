package project

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/project/projecttest"
)

// Outside a project there is nothing to stand in, and the caller's ordinary
// fallback takes over.
func TestStandingAtNilOutsideAProject(t *testing.T) {
	root := t.TempDir()

	standing, err := StandingAt(root)
	if err != nil {
		t.Fatal(err)
	}
	if standing != nil {
		t.Fatalf("standing = %+v outside a project", standing)
	}
}

// Nothing to resolve is not a reason to look for a project.
func TestStandingResolveNamesEmptyWithNoNames(t *testing.T) {
	standing := &Standing{Root: projectRoot(t), Lock: lock.New()}

	if mounts, err := standing.ResolveNames(context.Background(), "", nil); mounts != nil || err != nil {
		t.Fatalf("mounts = %v, err = %v, want nil and no error with no names", mounts, err)
	}
}

// A required overlay the project has not pinned and nothing installed answers
// is left for the caller to acquire: an empty path, no error.
func TestStandingResolveNamesLeavesAnUnpinnedNameEmpty(t *testing.T) {
	root := projectRoot(t)
	if err := lock.Publish(root, lock.New()); err != nil {
		t.Fatal(err)
	}
	standing, err := StandingAt(root)
	if err != nil || standing == nil {
		t.Fatalf("StandingAt: standing = %v, err = %v", standing, err)
	}

	mounts, err := standing.ResolveNames(context.Background(), "", []string{"ubuntu24/build-essential"})
	if err != nil {
		t.Fatalf("an unpinned required overlay was refused: %v", err)
	}
	if len(mounts) != 1 || mounts[0].Path != "" {
		t.Errorf("mounts = %+v, want one with no path", mounts)
	}
}

// A pinned name whose artifact is not vendored is the same refusal, not a
// crash or a silent skip.
func TestStandingResolveNamesRefusesAMissingArtifact(t *testing.T) {
	root := projectRoot(t)
	l := lock.New()
	l.Pins["ubuntu24/build-essential"] = pinOf("provenance/ghost@000000000000")
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}
	standing, err := StandingAt(root)
	if err != nil || standing == nil {
		t.Fatalf("StandingAt: standing = %v, err = %v", standing, err)
	}

	if _, err := standing.ResolveNames(context.Background(), "", []string{"ubuntu24/build-essential"}); err == nil {
		t.Fatal("a pin with no vendored artifact was accepted")
	}
}

// A lock with no base pin at all — one an older or hand-built lock could
// still have — falls through rather than erroring, matching a caller with
// its own ordinary default.
func TestStandingBaseEmptyWithNoBasePin(t *testing.T) {
	standing := &Standing{Root: projectRoot(t), Lock: lock.New()}

	path, err := standing.Base(context.Background())
	if path != "" || err != nil {
		t.Fatalf("path = %q, err = %v, want empty and no error with no base pin", path, err)
	}
}

// An unresolved base pin refuses naming `project restore`, never a silent
// fall back to this machine's configured default_distro.
func TestStandingBaseRefusesAnUnresolvedBase(t *testing.T) {
	root := projectRoot(t)
	l := lock.New()
	l.Pins[lock.BaseKey] = pinOf("provenance/ghost@000000000000")
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}
	standing, err := StandingAt(root)
	if err != nil || standing == nil {
		t.Fatalf("StandingAt: standing = %v, err = %v", standing, err)
	}

	if _, err := standing.Base(context.Background()); err == nil {
		t.Fatal("an unresolved base pin was accepted")
	}
}

// With no base pin, SelectedDistro answers "" rather than erroring — the
// safe default for a completion or display path.
func TestStandingSelectedDistroEmptyWithNoBasePin(t *testing.T) {
	standing := &Standing{Root: projectRoot(t), Lock: lock.New()}

	if got := standing.SelectedDistro(); got != "" {
		t.Fatalf("SelectedDistro() = %q, want empty with no base pin", got)
	}
}

// A launch restores the pins it is missing: of the root and of the names it mounts. What no pin answers is not one.
func TestStandingAbsentListsThePinsARestoreSupplies(t *testing.T) {
	root := projectRoot(t)
	base, _ := vendor(t, root, "ubuntu24/base", "echo base\n")
	tool, _ := vendor(t, root, "tool/1.0", "echo tool\n")
	other, _ := vendor(t, root, "other/1.0", "echo other\n")
	l := lock.New()
	l.Pins[lock.BaseKey] = pinOf(base)
	l.Pins["tool/1.0"] = pinOf(tool)
	l.Pins["other/1.0"] = pinOf(other)
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}
	standing, err := StandingAt(root)
	if err != nil || standing == nil {
		t.Fatalf("StandingAt: standing = %v, err = %v", standing, err)
	}

	pins, err := standing.Absent(context.Background(), root, []string{"tool", "tool/1.0", "unpinned/2.0"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{lock.BaseKey, "tool/1.0"}; !slices.Equal(pins, want) {
		t.Errorf("pins = %v, want %v", pins, want)
	}
}

// A pinned env.sqf under a writable image that a registry holds is restored. One that no registry holds is refused.
func TestStandingAbsentTakesTheSnapshotUnderAnImage(t *testing.T) {
	root := t.TempDir()
	if err := lock.Publish(root, lock.New()); err != nil {
		t.Fatal(err)
	}
	projecttest.PinEnv(t, root, "env.sqf", "one")
	if err := os.Remove(filepath.Join(root, "env.sqf")); err != nil {
		t.Fatal(err)
	}
	standing, err := StandingAt(root)
	if err != nil || standing == nil {
		t.Fatalf("StandingAt: standing = %v, err = %v", standing, err)
	}
	img := filepath.Join(root, "env.img")

	if _, err := standing.Absent(context.Background(), root, nil, img); err == nil || !strings.Contains(err.Error(), "cannot be restored") {
		t.Errorf("with no registry: err = %v", err)
	}

	artifact, _ := standing.Lock.Pins["path:env.sqf"].For(meta.NativeArch())
	standing.Lock.Remotes = map[string][]lock.Remote{artifact: {{Repository: "ghcr.io/lab/project"}}}
	pins, err := standing.Absent(context.Background(), root, nil, img)
	if err != nil || !slices.Equal(pins, []string{"path:env.sqf"}) {
		t.Errorf("pins = %v, err = %v", pins, err)
	}
}
