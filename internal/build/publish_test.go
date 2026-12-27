package build

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/key"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
)

// packOverlay writes an overlay of demo/1 to path whose identity follows from recipe.
func packOverlay(t *testing.T, path, recipe string) meta.KeyRef {
	t.Helper()
	for _, bin := range []string{"mksquashfs", "unsquashfs"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not available", bin)
		}
	}
	const name, typ = "demo/1", artifact.TypeApp
	root := t.TempDir()
	dir := filepath.Join(root, meta.DirName)
	m := meta.Manifest{
		SchemaVersion: meta.SchemaVersion, Name: name, Type: typ,
		BuildType: meta.BuildTypeScript, Platform: meta.NativePlatform(),
		Source: meta.Source{Files: []string{meta.RecipeFileName}},
	}
	derived, err := key.Generate(m, key.Sources{meta.RecipeFileName: []byte(recipe)})
	if err != nil {
		t.Fatal(err)
	}
	m.Keys = derived.Keys()
	if err := errors.Join(
		meta.StageRuntime(dir, meta.Runtime{
			SchemaVersion: meta.SchemaVersion, Name: name, Type: typ,
			Platform: m.Platform, Prefix: meta.Prefix(name, typ),
		}),
		meta.StageBytes(dir, meta.RecipeFileName, []byte(recipe)),
		meta.StageManifest(dir, m),
		os.MkdirAll(filepath.Join(root, "cnt", name), 0o755),
	); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("mksquashfs", root, path, "-no-progress", "-noappend", "-quiet", "-no-xattrs").CombinedOutput(); err != nil {
		t.Fatalf("mksquashfs: %v\n%s", err, out)
	}
	return derived.Identity.Ref
}

// updateObject is an --update of demo/1 in an images directory, with oldRecipe installed and newRecipe built.
func updateObject(t *testing.T, oldRecipe, newRecipe string) *BuildObject {
	t.Helper()
	dir := t.TempDir()
	prev := config.GlobalDataPaths
	config.GlobalDataPaths.ImagesDirs = []string{dir}
	t.Cleanup(func() { config.GlobalDataPaths = prev; invalidateInstalledOverlays() })

	b := &BuildObject{
		spec:   Spec{Image: ImageSpec{Name: "demo/1", Type: artifact.TypeApp}},
		tgt:    targetFor(filepath.Join(dir, "demo--1.sqf")),
		update: true,
	}
	b.tgt.Prepared = b.tgt.Path + ".local-cn-1.part"
	packOverlay(t, b.tgt.Path, oldRecipe)
	packOverlay(t, b.tgt.Prepared, newRecipe)
	return b
}

func contents(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func storeEntries(t *testing.T, b *BuildObject) []string {
	t.Helper()
	entries, err := filepath.Glob(filepath.Join(filepath.Dir(b.tgt.Path), "store", "*.sqf"))
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func hold(t *testing.T, path string) {
	t.Helper()
	lock, err := image.AcquireLock(path, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lock.Close() }) //nolint:errcheck
}

func TestPublishReplacesAFreeOverlay(t *testing.T) {
	b := updateObject(t, "echo old\n", "echo new\n")
	built := contents(t, b.tgt.Prepared)
	if _, err := b.publish(t.Context(), b.tgt.Prepared, b.tgt.Path); err != nil {
		t.Fatal(err)
	}
	if contents(t, b.tgt.Path) != built || len(storeEntries(t, b)) != 0 {
		t.Error("a free overlay was not simply replaced")
	}
}

// The container starts after the check made when the build starts.
func TestPublishMovesAnOverlayInUseIntoTheStore(t *testing.T) {
	b := updateObject(t, "echo old\n", "echo new\n")
	if skip, err := checkShouldBuild(b); skip || err != nil {
		t.Fatalf("skip=%v err=%v", skip, err)
	}
	hold(t, b.tgt.Path)
	old, built := contents(t, b.tgt.Path), contents(t, b.tgt.Prepared)

	path, err := b.publish(t.Context(), b.tgt.Prepared, b.tgt.Path)
	if err != nil {
		t.Fatal(err)
	}
	if path != b.tgt.Path || contents(t, path) != built {
		t.Errorf("the new build is not at the name: %s", path)
	}
	entries := storeEntries(t, b)
	if len(entries) != 1 || contents(t, entries[0]) != old {
		t.Fatalf("store holds %v, want the old build", entries)
	}
	if err := image.CheckAvailable(entries[0], true); !errors.Is(err, image.ErrInUse) {
		t.Errorf("moved build: err = %v, want ErrInUse", err)
	}
}

func TestPublishRefusesTheSameIdentityInUse(t *testing.T) {
	b := updateObject(t, "echo same\n", "echo same\n")
	hold(t, b.tgt.Path)
	if _, err := b.publish(t.Context(), b.tgt.Prepared, b.tgt.Path); !errors.Is(err, image.ErrInUse) {
		t.Errorf("err = %v, want ErrInUse", err)
	}
	if len(storeEntries(t, b)) != 0 {
		t.Error("the refused build reached the store")
	}
}

func TestPublishFilesTheBuildWhenTheInstalledOneMustStay(t *testing.T) {
	cases := map[string]func(*testing.T, string){
		"protected": func(t *testing.T, path string) {
			if err := os.Chmod(path, 0o444); err != nil {
				t.Fatal(err)
			}
		},
		"no identity": func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("not an overlay"), 0o644); err != nil {
				t.Fatal(err)
			}
			hold(t, path)
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			b := updateObject(t, "echo old\n", "echo new\n")
			setup(t, b.tgt.Path)
			old, built := contents(t, b.tgt.Path), contents(t, b.tgt.Prepared)
			path, err := b.publish(t.Context(), b.tgt.Prepared, b.tgt.Path)
			if err != nil {
				t.Fatal(err)
			}
			if contents(t, b.tgt.Path) != old {
				t.Error("the installed overlay was replaced")
			}
			if path == b.tgt.Path || contents(t, path) != built {
				t.Errorf("the new build is not in the store: %s", path)
			}
		})
	}
}

// An overlay at a path of the user's own has no store, so one in use is refused at the start and at the end.
func TestUpdateAtAPathRefusesAnOverlayInUse(t *testing.T) {
	b := updateObject(t, "echo old\n", "echo new\n")
	config.GlobalDataPaths.ImagesDirs = []string{t.TempDir()}
	hold(t, b.tgt.Path)
	if _, err := checkShouldBuild(b); !errors.Is(err, image.ErrInUse) {
		t.Errorf("at the start: err = %v, want ErrInUse", err)
	}
	if _, err := b.publish(t.Context(), b.tgt.Prepared, b.tgt.Path); !errors.Is(err, image.ErrInUse) {
		t.Errorf("at the end: err = %v, want ErrInUse", err)
	}
}

func TestRefuseSameInUse(t *testing.T) {
	b := updateObject(t, "echo old\n", "echo new\n")
	same := packOverlay(t, filepath.Join(t.TempDir(), "x.sqf"), "echo old\n")
	other := meta.KeyRef{Scheme: same.Scheme, SHA256: strings.Repeat("0", 64)}
	predict := func(ref meta.KeyRef) func() (meta.KeyRef, error) {
		return func() (meta.KeyRef, error) { return ref, nil }
	}
	if err := b.refuseSameInUse(predict(same)); err != nil {
		t.Errorf("a free overlay was refused: %v", err)
	}
	hold(t, b.tgt.Path)
	if err := b.refuseSameInUse(predict(other)); err != nil {
		t.Errorf("another identity was refused: %v", err)
	}
	if err := b.refuseSameInUse(predict(same)); !errors.Is(err, image.ErrInUse) {
		t.Errorf("err = %v, want ErrInUse", err)
	}
}

// A store build leaves the installed overlay alone, so a protected one does not stop its update.
func TestUpdateIntoTheStoreIgnoresAProtectedOverlay(t *testing.T) {
	b := updateObject(t, "echo old\n", "echo new\n")
	if err := os.Chmod(b.tgt.Path, 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err := checkShouldBuild(b); !errors.Is(err, image.ErrProtected) {
		t.Errorf("plain update: err = %v, want ErrProtected", err)
	}
	b.storeOverflow = true
	if _, err := checkShouldBuild(b); err != nil {
		t.Errorf("store update: %v", err)
	}
}
