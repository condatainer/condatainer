package build

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/key"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
)

// packDependency builds a real .sqf a dependency edge can be read out of. A
// locked rebuild supplies every dependency as a path, so a path is what the
// interesting cases hand to dependencyKeys.
func packDependency(t *testing.T, filename, name, recipe string) (string, meta.Manifest) {
	t.Helper()
	if _, err := exec.LookPath("mksquashfs"); err != nil {
		t.Skip("mksquashfs not available")
	}

	manifest := meta.Manifest{
		SchemaVersion: meta.SchemaVersion,
		Name:          name,
		Type:          artifact.TypeApp,
		BuildType:     "script",
		Platform:      meta.NativePlatform(),
		Source:        meta.Source{Files: []string{meta.RecipeFileName}},
	}
	derived, err := key.Generate(manifest, key.Sources{meta.RecipeFileName: []byte(recipe)})
	if err != nil {
		t.Fatal(err)
	}
	manifest.Keys = derived.Keys()

	root := t.TempDir()
	dir := filepath.Join(root, meta.DirName)
	if err := meta.StageRuntime(dir, meta.Runtime{
		SchemaVersion: meta.SchemaVersion,
		Name:          name,
		Type:          artifact.TypeApp,
		Platform:      meta.NativePlatform(),
		Prefix:        "/cnt/" + name,
	}); err != nil {
		t.Fatal(err)
	}
	if err := meta.StageManifest(dir, manifest); err != nil {
		t.Fatal(err)
	}
	if err := meta.StageBytes(dir, meta.RecipeFileName, []byte(recipe)); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(t.TempDir(), filename)
	cmd := exec.Command("mksquashfs", root, out, "-no-progress", "-noappend", "-quiet", "-no-xattrs")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mksquashfs: %v\n%s", err, output)
	}
	return out, manifest
}

// A path is recognized before it is parsed, never after. module.ParseDep
// *succeeds* on an overlay path and normalizes it into a name, turning
// .../hello--1.0.sqf into ".../hello/1.0.sqf" — which names nothing, so no
// manifest is read and the edge carries no keys at all. A locked rebuild
// supplies every dependency as a path, so that is its whole edge set.
func TestDependencyKeysReadsAPathDependencysKeys(t *testing.T) {
	path, manifest := packDependency(t, "zlib--1.3.sqf", "zlib/1.3", "#TYPE:app\necho zlib\n")

	b := &BuildObject{spec: Spec{Dependencies: []string{path}}}
	deps, err := b.dependencyKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if len(deps) != 1 {
		t.Fatalf("got %d edges, want 1", len(deps))
	}
	if deps[0].Name != manifest.Name {
		t.Errorf("edge name = %q, want the name the image records, %q", deps[0].Name, manifest.Name)
	}
	if deps[0].Identity != manifest.Keys.Identity {
		t.Errorf("edge identity = %+v, want %+v", deps[0].Identity, manifest.Keys.Identity)
	}
	if deps[0].Equiv != manifest.Keys.Equiv {
		t.Errorf("edge equivalence = %+v, want %+v", deps[0].Equiv, manifest.Keys.Equiv)
	}
	if got := b.depImagePaths[manifest.Name]; got != path {
		t.Errorf("capsule would be composed from %q, want %q", got, path)
	}
}

// A path that is not there keeps the name it was given.
func TestDependencyKeysKeepsAMissingPathIntact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hello--1.0.sqf")

	b := &BuildObject{spec: Spec{Dependencies: []string{path}}}
	deps, err := b.dependencyKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if len(deps) != 1 {
		t.Fatalf("got %d edges, want 1", len(deps))
	}
	if deps[0].Name != path {
		t.Errorf("edge name = %q, want the path verbatim, %q", deps[0].Name, path)
	}
}

// A name dependency is still normalized: a constraint is a build-time request,
// never part of the edge an artifact records.
func TestDependencyKeysNormalizesANameDependency(t *testing.T) {
	b := &BuildObject{spec: Spec{Dependencies: []string{"samtools/1.21 max=1.21.5"}}}
	deps, err := b.dependencyKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if len(deps) != 1 {
		t.Fatalf("got %d edges, want 1", len(deps))
	}
	if deps[0].Name != "samtools/1.21" {
		t.Errorf("edge name = %q, want the resolved name/version", deps[0].Name)
	}
}

// A range picks the installed version the build mounts, so the edge names that
// version and carries its keys, not the newest in range, which may not be
// installed at all.
func TestDependencyKeysRecordsTheVersionAConstraintResolvesTo(t *testing.T) {
	path, manifest := packDependency(t, "samtools--1.20.sqf", "samtools/1.20", "#TYPE:app\necho samtools\n")

	root := t.TempDir()
	images := filepath.Join(root, "condatainer", "images")
	if err := os.MkdirAll(images, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, filepath.Join(images, "samtools--1.20.sqf")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SCRATCH", root)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("CNT_EXTRA_ROOT", "")
	t.Setenv("CNT_ROOT", "")
	config.InitDataPaths()
	InvalidateInstalledOverlays()
	t.Cleanup(func() { config.InitDataPaths(); InvalidateInstalledOverlays() })

	b := &BuildObject{spec: Spec{Dependencies: []string{"samtools/1 min=1.10"}}}
	deps, err := b.dependencyKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if len(deps) != 1 {
		t.Fatalf("got %d edges, want 1", len(deps))
	}
	if deps[0].Name != "samtools/1.20" || deps[0].Identity != manifest.Keys.Identity {
		t.Errorf("edge = %s %+v, want the installed samtools/1.20 and its identity", deps[0].Name, deps[0].Identity)
	}
}

// The recipe runs with the images the keys were read from, whatever takes their names afterwards.
func TestRecipeRunsWithTheDependenciesItsKeysRecord(t *testing.T) {
	first, manifest := packDependency(t, "zlib--1.3.sqf", "zlib/1.3", "#TYPE:app\necho one\n")
	b, _ := isolatedScriptBuild(t)
	b.spec.Image = ImageSpec{Name: "grch38/index", Type: artifact.TypeData}
	b.ws.MetaDir = filepath.Join(b.ws.Root, meta.DirName)
	recipe := SourceFile{Name: meta.RecipeFileName, Data: []byte("echo build\n")}
	b.spec.Source = SourceSpec{Script: &ScriptSource{File: recipe}}
	b.embedSource(recipe)
	b.spec.Dependencies = []string{first}
	if err := b.deriveKeys(context.Background()); err != nil {
		t.Fatal(err)
	}

	opts, _, err := b.buildExecOpts()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(opts.Overlays, []string{first}) {
		t.Errorf("Overlays = %v, want %s", opts.Overlays, first)
	}
	if len(b.dependencies) != 1 || b.dependencies[0].Identity != manifest.Keys.Identity {
		t.Errorf("dependencies = %+v, want the identity of the mounted image", b.dependencies)
	}

	b.spec.Dependencies = []string{filepath.Join(t.TempDir(), "gone--1.sqf")}
	if err := b.deriveKeys(context.Background()); err == nil {
		t.Error("keys were derived without an installed dependency")
	}
}

func TestDependencyKeysRefusesAnUnreadableImage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hello--1.0.sqf")
	if err := os.WriteFile(path, []byte("hsqs"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := &BuildObject{spec: Spec{Dependencies: []string{path}}}
	if deps, err := b.dependencyKeys(context.Background()); err == nil {
		t.Errorf("got %+v, want an error", deps)
	}
}

func TestDependencyKeysReturnsNothingForNoDependencies(t *testing.T) {
	b := &BuildObject{}
	if deps, err := b.dependencyKeys(context.Background()); deps != nil || err != nil {
		t.Errorf("got %v, want nil", deps)
	}
}
