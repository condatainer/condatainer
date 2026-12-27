package project

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/project/lock"
)

// A file that differs from its pin is listed, and a run of it names both ways out.
// A missing one is restore's to supply.
func TestAChangedPinnedFile(t *testing.T) {
	built, _ := packArtifact(t, "x.sqf", "testdata/new/1.0", "echo new\n")
	root := projectRoot(t)
	relative, _ := vendor(t, root, "testdata/old/1.0", "echo old\n")
	l := lock.New()
	l.Pins[lock.PathPrefix+"x.sqf"] = pinOf(relative)
	requests := []lock.Request{{Key: lock.PathPrefix + "x.sqf", Kind: lock.KindPath, Path: "x.sqf"}}
	refusal := func() string {
		resolution, err := Resolve(context.Background(), root, l, requests, ResolveOptions{LiveResolve: true})
		if err != nil || resolution.Refusal() == nil {
			t.Fatalf("resolution = %+v, err = %v, want a refusal", resolution, err)
		}
		return resolution.Refusal().Error()
	}

	if got := ChangedFiles(root, l, verifiedOf(l, root)); got != nil {
		t.Errorf("changed with no file = %v, want none", got)
	}
	if got := refusal(); strings.Contains(got, "project pin") || !strings.Contains(got, "project restore") {
		t.Errorf("missing file: %s", got)
	}

	data, err := os.ReadFile(built)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "x.sqf"), data, 0o664); err != nil {
		t.Fatal(err)
	}
	if got := ChangedFiles(root, l, verifiedOf(l, root)); !slices.Equal(got, []string{"x.sqf"}) {
		t.Errorf("changed = %v, want x.sqf", got)
	}
	got := refusal()
	for _, want := range []string{"differs from the pinned testdata/old/1.0", "project pin --project " + root + " path:x.sqf", "--replace"} {
		if !strings.Contains(got, want) {
			t.Errorf("changed file: missing %q in %s", want, got)
		}
	}

	// A file pin does not take is not offered to it.
	if err := os.WriteFile(filepath.Join(root, "x.sqf"), []byte("not an overlay"), 0o664); err != nil {
		t.Fatal(err)
	}
	if got := refusal(); strings.Contains(got, "project pin") || !strings.Contains(got, "to bring back the pinned file") {
		t.Errorf("unpinnable file: %s", got)
	}

	link := func(to string) {
		if err := os.Remove(filepath.Join(root, "x.sqf")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(to, filepath.Join(root, "x.sqf")); err != nil {
			t.Fatal(err)
		}
	}

	// A restore does not replace a symlink, so it is not offered. The build behind it can be pinned.
	link(built)
	if got := refusal(); !strings.Contains(got, "differs from the pinned") || !strings.Contains(got, "project pin") || strings.Contains(got, "project restore") {
		t.Errorf("symlink to another build: %s", got)
	}
	link("gone.sqf")
	if got := ChangedFiles(root, l, verifiedOf(l, root)); !slices.Equal(got, []string{"x.sqf"}) {
		t.Errorf("changed = %v, want the broken symlink", got)
	}
	if got := refusal(); !strings.Contains(got, "a broken symlink is there") || strings.Contains(got, "condatainer") {
		t.Errorf("broken symlink: %s", got)
	}
}

// verifiedOf is the verification of l a command would pass to ChangedFiles.
func verifiedOf(l *lock.Lock, root string) *lock.Verified {
	verified, _ := lock.Verify(root, l)
	return verified
}
