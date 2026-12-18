package lock

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/capsule"
	"github.com/condatainer/condatainer/internal/artifact/key"
	"github.com/condatainer/condatainer/internal/artifact/meta"
)

// recipeArtifact builds a manifest whose keys really are what its recipe
// derives, so verification exercises regeneration rather than a stub.
//
// Only data may declare dependencies — an app is self-contained — and the key
// schemes enforce that at generation, so a fixture with edges is data.
func recipeArtifact(t *testing.T, name, recipe string, deps ...meta.Dependency) (meta.Manifest, map[string][]byte) {
	t.Helper()
	typ := artifact.TypeApp
	if len(deps) > 0 {
		typ = artifact.TypeData
	}
	manifest := meta.Manifest{
		SchemaVersion: meta.SchemaVersion,
		Name:          name,
		Type:          typ,
		BuildType:     "script",
		Platform:      meta.Platform{OS: "linux", Arch: meta.NativeArch()},
		Source:        meta.Source{Files: []string{meta.RecipeFileName}},
		Dependencies:  deps,
	}
	sources := key.Sources{meta.RecipeFileName: []byte(recipe)}
	derived, err := key.Generate(manifest, sources)
	if err != nil {
		t.Fatalf("generate keys for %s: %v", name, err)
	}
	manifest.Keys = derived.Keys()
	return manifest, map[string][]byte{meta.RecipeFileName: []byte(recipe)}
}

// vendor writes an artifact into cnt-lock/provenance/ and returns its relative path.
func vendor(t *testing.T, root string, manifest meta.Manifest, files map[string][]byte) string {
	t.Helper()
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	all := map[string][]byte{meta.FileName: data}
	for name, body := range files {
		all[name] = body
	}
	relative, err := StageEntry(root, capsule.EntryName(manifest.Name, manifest.Keys.Identity.Digest()), all)
	if err != nil {
		t.Fatal(err)
	}
	return relative
}

func edge(manifest meta.Manifest) meta.Dependency {
	return meta.Dependency{Name: manifest.Name, Type: manifest.Type,
		Identity: manifest.Keys.Identity, Equiv: manifest.Keys.Equiv, Role: meta.RoleApp}
}

func projectRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, DirName), 0o775); err != nil {
		t.Fatal(err)
	}
	return root
}

func problemText(problems []Problem) string {
	var b strings.Builder
	for _, problem := range problems {
		b.WriteString(problem.String())
		b.WriteString("\n")
	}
	return b.String()
}

func TestVerifyAcceptsACompleteClosure(t *testing.T) {
	root := projectRoot(t)
	dep, depFiles := recipeArtifact(t, "zlib/1.3", "echo zlib\n")
	depPath := vendor(t, root, dep, depFiles)
	app, appFiles := recipeArtifact(t, "star/2.7.11b", "echo star\n", edge(dep))
	appPath := vendor(t, root, app, appFiles)

	l := New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)

	verified, problems := Verify(root, l)
	if len(problems) != 0 {
		t.Fatalf("problems:\n%s", problemText(problems))
	}
	if !verified.Reachable[appPath] || !verified.Reachable[depPath] {
		t.Fatalf("closure = %#v, want both entries reachable", verified.Reachable)
	}
	if verified.Entries[appPath].Identity != app.Keys.Identity {
		t.Errorf("identity was not regenerated to the recorded value")
	}
	if got := string(verified.Entries[appPath].Sources[meta.RecipeFileName]); got != "echo star\n" {
		t.Errorf("entry sources hold the recipe %q, want the vendored bytes", got)
	}
}

// The lock is a rebuild specification, so a missing source is fatal even when
// the manifest and directory name look right.
func TestVerifyRejectsAMissingRecipe(t *testing.T) {
	root := projectRoot(t)
	app, appFiles := recipeArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, appFiles)
	if err := os.Remove(filepath.Join(Dir(root), appPath, meta.RecipeFileName)); err != nil {
		t.Fatal(err)
	}

	l := New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)
	if _, problems := Verify(root, l); len(problems) == 0 {
		t.Fatal("a vendored artifact with no recipe verified")
	}
}

// Removing any transitive dependency's directory breaks the closure, even
// though the pinned artifact itself is intact.
func TestVerifyRejectsAnUnvendoredDependency(t *testing.T) {
	root := projectRoot(t)
	dep, depFiles := recipeArtifact(t, "zlib/1.3", "echo zlib\n")
	depPath := vendor(t, root, dep, depFiles)
	app, appFiles := recipeArtifact(t, "star/2.7.11b", "echo star\n", edge(dep))
	appPath := vendor(t, root, app, appFiles)
	if err := os.RemoveAll(filepath.Join(Dir(root), depPath)); err != nil {
		t.Fatal(err)
	}

	l := New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)
	_, problems := Verify(root, l)
	if !strings.Contains(problemText(problems), "is not vendored") {
		t.Fatalf("problems:\n%s", problemText(problems))
	}
}

// An edge with no recorded keys cannot be followed, so a lock containing one is
// not a rebuild specification.
func TestVerifyRejectsAnUnrecordedEdge(t *testing.T) {
	root := projectRoot(t)
	app, appFiles := recipeArtifact(t, "star/2.7.11b", "echo star\n",
		meta.Dependency{Name: "mystery/1.0", Type: artifact.TypeApp, Role: meta.RoleApp, Records: "unrecorded"})
	appPath := vendor(t, root, app, appFiles)

	l := New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)
	_, problems := Verify(root, l)
	if !strings.Contains(problemText(problems), "no complete keys") {
		t.Fatalf("problems:\n%s", problemText(problems))
	}
}

// The directory name is addressing, not identity: renaming it must not make a
// different artifact answer to the name.
func TestVerifyRejectsARenamedDirectory(t *testing.T) {
	root := projectRoot(t)
	app, appFiles := recipeArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, appFiles)
	moved := EntryPath("star--9.9.9@aaaaaaaaaaaa")
	if err := os.Rename(filepath.Join(Dir(root), appPath), filepath.Join(Dir(root), moved)); err != nil {
		t.Fatal(err)
	}

	l := New()
	l.Pins["star/2.7.11b"] = pinOf(moved)
	_, problems := Verify(root, l)
	if !strings.Contains(problemText(problems), "directory name does not match") {
		t.Fatalf("problems:\n%s", problemText(problems))
	}
}

// Editing a vendored recipe changes what it derives, which is the whole point
// of regenerating rather than trusting the manifest.
func TestVerifyRejectsAnEditedRecipe(t *testing.T) {
	root := projectRoot(t)
	app, appFiles := recipeArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, appFiles)
	if err := os.WriteFile(filepath.Join(Dir(root), appPath, meta.RecipeFileName), []byte("echo tampered\n"), 0o664); err != nil {
		t.Fatal(err)
	}

	l := New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)
	_, problems := Verify(root, l)
	if !strings.Contains(problemText(problems), "do not regenerate") {
		t.Fatalf("problems:\n%s", problemText(problems))
	}
}

// A pin names one release, so its key is that release's name. A scan never
// makes a ranged key, but a hand-edited lock could carry one, so verification
// refuses it.
func TestVerifyRefusesAConstrainedPinKey(t *testing.T) {
	root := projectRoot(t)
	app, appFiles := recipeArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, appFiles)

	l := New()
	l.Pins["star/2.7.11b min=2.7.0"] = pinOf(appPath)
	_, problems := Verify(root, l)
	if len(problems) == 0 {
		t.Fatal("a constrained pin key was accepted")
	}
	if !strings.Contains(problemText(problems), "a pin names one release") {
		t.Errorf("problem does not say a pin names one release:\n%s", problemText(problems))
	}
}

func TestVerifyReportsUnreachableEntries(t *testing.T) {
	root := projectRoot(t)
	app, appFiles := recipeArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, appFiles)
	orphan, orphanFiles := recipeArtifact(t, "cutadapt/5.0", "echo cutadapt\n")
	vendor(t, root, orphan, orphanFiles)

	l := New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)
	_, problems := Verify(root, l)
	if !strings.Contains(problemText(problems), "not reachable") {
		t.Fatalf("problems:\n%s", problemText(problems))
	}
}

// A diamond stores one directory per (name, identity) and both parents reach it.
func TestVerifyHandlesADiamond(t *testing.T) {
	root := projectRoot(t)
	shared, sharedFiles := recipeArtifact(t, "zlib/1.3", "echo zlib\n")
	sharedPath := vendor(t, root, shared, sharedFiles)
	left, leftFiles := recipeArtifact(t, "star/2.7.11b", "echo star\n", edge(shared))
	leftPath := vendor(t, root, left, leftFiles)
	right, rightFiles := recipeArtifact(t, "cutadapt/5.0", "echo cutadapt\n", edge(shared))
	rightPath := vendor(t, root, right, rightFiles)

	l := New()
	l.Pins["star/2.7.11b"] = pinOf(leftPath)
	l.Pins["cutadapt/5.0"] = pinOf(rightPath)

	verified, problems := Verify(root, l)
	if len(problems) != 0 {
		t.Fatalf("problems:\n%s", problemText(problems))
	}
	if len(verified.Reachable) != 3 || !verified.Reachable[sharedPath] {
		t.Fatalf("closure = %#v", verified.Reachable)
	}
}

func TestVerifyRejectsAnOriginForAnAbsentArtifact(t *testing.T) {
	root := projectRoot(t)
	app, appFiles := recipeArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, appFiles)

	l := New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)
	if err := l.AddRemote("provenance/ghost--1.0@aaaaaaaaaaaa", Remote{Repository: "ghcr.io/x/y", ManifestDigest: digestA}); err != nil {
		t.Fatal(err)
	}
	_, problems := Verify(root, l)
	if !strings.Contains(problemText(problems), "remote refers to an overlay that is not vendored") {
		t.Fatalf("problems:\n%s", problemText(problems))
	}
}

// Verification is checkout-local: no images, no catalog, no config, no network.
func TestVerifyNeedsNoPayload(t *testing.T) {
	root := projectRoot(t)
	app, appFiles := recipeArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, appFiles)

	l := New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)
	t.Setenv("CNT_ROOT", filepath.Join(root, "nonexistent"))
	t.Setenv("SCRATCH", filepath.Join(root, "nonexistent"))
	if _, problems := Verify(root, l); len(problems) != 0 {
		t.Fatalf("verification touched something outside the checkout:\n%s", problemText(problems))
	}
}

// A vendored definition is read as one, so its noarch input does not make it noarch.
func TestReadRecipeReadsAVendoredDefinition(t *testing.T) {
	def := "#INPUT: deb arch=noarch url=https://example.invalid/a.deb\nBootstrap: docker\nFrom: ubuntu:24.04\n%post\n  true\n"
	archs, noRebuild := readRecipe(meta.BuildTypeDef, map[string][]byte{meta.RecipeFileName: []byte(def)})
	if len(archs) != 0 || noRebuild != "" {
		t.Errorf("archs = %v, noRebuild = %q; want no restriction", archs, noRebuild)
	}
}

// countEntryReads records every entry directory read from disk until the test ends.
func countEntryReads(t *testing.T) map[string]int {
	t.Helper()
	reads := map[string]int{}
	onEntryRead = func(relative string) { reads[relative]++ }
	t.Cleanup(func() { onEntryRead = nil })
	return reads
}

// A later check reads only the entries it was not given, and one pruned from the result is read again.
func TestVerifiedWithReadsOnlyWhatItDoesNotHold(t *testing.T) {
	root := projectRoot(t)
	first, firstFiles := recipeArtifact(t, "zlib/1.3", "echo zlib\n")
	firstPath := vendor(t, root, first, firstFiles)
	l := New()
	l.Pins["zlib/1.3"] = pinOf(firstPath)
	verified, _ := Verify(root, l)

	second, secondFiles := recipeArtifact(t, "bwa/0.7", "echo bwa\n")
	secondPath := vendor(t, root, second, secondFiles)
	l.Pins["bwa/0.7"] = pinOf(secondPath)

	reads := countEntryReads(t)
	next, problems := verified.with(root, l, []string{firstPath, secondPath})
	if len(problems) != 0 {
		t.Fatalf("problems:\n%s", problemText(problems))
	}
	if len(reads) != 1 || reads[secondPath] != 1 {
		t.Errorf("read %v, want only %s once", reads, secondPath)
	}
	if !next.Reachable[firstPath] || !next.Reachable[secondPath] {
		t.Errorf("reachable = %v, want both entries", next.Reachable)
	}

	clear(reads)
	dropped := next.without([]string{secondPath})
	if _, held := dropped.Entries[secondPath]; held {
		t.Fatalf("%s is still held after it was dropped", secondPath)
	}
	if _, held := next.Entries[secondPath]; !held {
		t.Errorf("dropping an entry changed the result it came from")
	}
	if _, problems := dropped.with(root, l, []string{secondPath}); len(problems) != 0 || reads[secondPath] != 1 {
		t.Errorf("read %v with problems %v, want %s read again", reads, problems, secondPath)
	}
}

// A pin that fails to verify is rolled back, and the next pin still reads nothing twice.
func TestApplyWithKeepsWhatARefusedPinRead(t *testing.T) {
	root := projectRoot(t)
	first, firstFiles := recipeArtifact(t, "zlib/1.3", "echo zlib\n")
	firstPath := vendor(t, root, first, firstFiles)
	l := New()
	verified, err := applyWith(root, l, "zlib/1.3", pinOf(firstPath), nil, []string{firstPath})
	if err != nil {
		t.Fatal(err)
	}

	reads := countEntryReads(t)
	if _, err := applyWith(root, l, "ghost/1.0", pinOf(EntryPath("ghost--1.0@aaaaaaaaaaaa")), verified, nil); err == nil {
		t.Fatal("a pin at a missing entry was accepted")
	}
	if _, pinned := l.Pins["ghost/1.0"]; pinned {
		t.Error("the refused pin was left in the lock")
	}

	second, secondFiles := recipeArtifact(t, "bwa/0.7", "echo bwa\n")
	secondPath := vendor(t, root, second, secondFiles)
	if _, err := applyWith(root, l, "bwa/0.7", pinOf(secondPath), verified, []string{secondPath}); err != nil {
		t.Fatal(err)
	}
	if len(reads) != 1 || reads[secondPath] != 1 {
		t.Errorf("read %v, want only %s once", reads, secondPath)
	}
}

// A recheck of a changed lock reads no entry directory.
func TestRecheckReadsNothing(t *testing.T) {
	root := projectRoot(t)
	artifact, files := recipeArtifact(t, "zlib/1.3", "echo zlib\n")
	path := vendor(t, root, artifact, files)
	l := New()
	l.Pins["zlib/1.3"] = pinOf(path)
	verified, _ := Verify(root, l)

	reads := countEntryReads(t)
	delete(l.Pins, "zlib/1.3")
	next, _ := verified.Recheck(root, l)
	if len(reads) != 0 {
		t.Errorf("read %v, want nothing", reads)
	}
	if next.Reachable[path] {
		t.Errorf("%s is still reachable with no pin", path)
	}
}
