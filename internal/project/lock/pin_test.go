package lock

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/capsule"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/store"
)

// fakeImage is an extracted /.cnt: what an image would yield, without needing
// squashfs tooling in a unit test.
type fakeImage struct {
	dir      string
	manifest meta.Manifest
}

// stageImage writes a /.cnt tree for one artifact plus the capsule entries it
// would carry, and returns an extractor that serves it.
func stageImage(t *testing.T, manifest meta.Manifest, files map[string][]byte, closure ...fakeImage) fakeImage {
	t.Helper()
	root := t.TempDir()
	metaDir := filepath.Join(root, meta.DirName)
	if err := os.MkdirAll(metaDir, 0o775); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeAll(t, metaDir, map[string][]byte{meta.FileName: data})
	writeAll(t, metaDir, files)
	// A runtime document is present in a real image and must never be vendored.
	writeAll(t, metaDir, map[string][]byte{meta.RuntimeFileName: []byte(`{"schema_version":1}`)})

	if len(closure) > 0 {
		capsuleDir := filepath.Join(metaDir, capsule.DirName)
		for _, dep := range closure {
			entry := filepath.Join(capsuleDir, capsule.EntryName(dep.manifest.Name, dep.manifest.Keys.Identity.Digest()))
			if err := os.MkdirAll(entry, 0o775); err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(dep.dir, meta.DirName)
			names, err := os.ReadDir(source)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range names {
				if name.IsDir() || name.Name() == meta.RuntimeFileName {
					continue
				}
				body, err := os.ReadFile(filepath.Join(source, name.Name()))
				if err != nil {
					t.Fatal(err)
				}
				writeAll(t, entry, map[string][]byte{name.Name(): body})
			}
		}
	}
	return fakeImage{dir: root, manifest: manifest}
}

func writeAll(t *testing.T, dir string, files map[string][]byte) {
	t.Helper()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o664); err != nil {
			t.Fatal(err)
		}
	}
}

// storeCandidate is what candidate resolution would have produced for a staged
// image, so vendoring can be exercised without squashfs tooling.
func storeCandidate(manifest meta.Manifest) store.Candidate {
	return store.Candidate{Name: manifest.Name, Path: "/fake/" + manifest.Name + ".sqf",
		Layout: store.LayoutFlat, Identity: manifest.Keys.Identity, Equiv: manifest.Keys.Equiv}
}

// vendorOnly drives the capture half directly. Candidate resolution needs a real
// verifiable .sqf, which a unit test has no way to build.
func vendorOnly(t *testing.T, root string, image fakeImage) ([]string, error) {
	t.Helper()
	staging := t.TempDir()
	if err := os.CopyFS(staging, os.DirFS(image.dir)); err != nil {
		t.Fatal(err)
	}
	vendored, _, err := vendorClosure(root, filepath.Join(staging, meta.DirName), storeCandidate(image.manifest))
	return vendored, err
}

func TestVendorClosureCapturesTheArtifactAndItsCapsule(t *testing.T) {
	root := projectRoot(t)
	dep, depFiles := recipeArtifact(t, "zlib/1.3", "echo zlib\n")
	depImage := stageImage(t, dep, depFiles)
	data, dataFiles := recipeArtifact(t, "index/1.0", "echo index\n", edge(dep))
	dataImage := stageImage(t, data, dataFiles, depImage)

	vendored, err := vendorOnly(t, root, dataImage)
	if err != nil {
		t.Fatal(err)
	}
	if len(vendored) != 2 {
		t.Fatalf("vendored = %v, want the artifact and its dependency", vendored)
	}

	l := New()
	l.Pins["index/1.0"] = pinOf(EntryPath(capsule.EntryName(data.Name, data.Keys.Identity.Digest())))
	if _, problems := Verify(root, l); len(problems) != 0 {
		t.Fatalf("a freshly vendored closure does not verify:\n%s", problemText(problems))
	}
}

// runtime.json is not part of any hashed preimage, so a lock carrying it would
// be carrying something it cannot verify.
func TestVendorClosureNeverCapturesRuntimeJSON(t *testing.T) {
	root := projectRoot(t)
	app, appFiles := recipeArtifact(t, "star/2.7.11b", "echo star\n")
	image := stageImage(t, app, appFiles)

	vendored, err := vendorOnly(t, root, image)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(Dir(root), vendored[0]))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() == meta.RuntimeFileName {
			t.Fatalf("runtime.json was vendored into %s", vendored[0])
		}
	}
}

// An artifact built over an unrecorded dependency cannot be rebuilt from the
// checkout, whatever its own sources say.
func TestVendorClosureRefusesIncompleteProvenance(t *testing.T) {
	root := projectRoot(t)
	incomplete := false
	data, dataFiles := recipeArtifact(t, "index/1.0", "echo index\n",
		meta.Dependency{Name: "mystery/1.0", Type: artifact.TypeApp, Role: meta.RoleApp, Records: "unrecorded"})
	data.ProvenanceComplete = &incomplete
	image := stageImage(t, data, dataFiles)

	if _, err := vendorOnly(t, root, image); !errors.Is(err, ErrInvalid) {
		t.Fatalf("error = %v, want ErrInvalid", err)
	}
}

func TestVendorClosureRefusesAKeylessArtifact(t *testing.T) {
	root := projectRoot(t)
	app, appFiles := recipeArtifact(t, "star/2.7.11b", "echo star\n")
	app.Keys = meta.Keys{}
	image := stageImage(t, app, appFiles)

	if _, err := vendorOnly(t, root, image); !errors.Is(err, ErrInvalid) {
		t.Fatalf("error = %v, want ErrInvalid", err)
	}
}

// A diamond stores one directory per (name, identity), so re-selecting a second
// parent confirms the shared entry rather than duplicating it.
func TestVendorClosureDeduplicatesADiamond(t *testing.T) {
	root := projectRoot(t)
	shared, sharedFiles := recipeArtifact(t, "zlib/1.3", "echo zlib\n")
	sharedImage := stageImage(t, shared, sharedFiles)
	left, leftFiles := recipeArtifact(t, "index/1.0", "echo index\n", edge(shared))
	right, rightFiles := recipeArtifact(t, "other/1.0", "echo other\n", edge(shared))

	if _, err := vendorOnly(t, root, stageImage(t, left, leftFiles, sharedImage)); err != nil {
		t.Fatal(err)
	}
	if _, err := vendorOnly(t, root, stageImage(t, right, rightFiles, sharedImage)); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(ProvenancePath(root))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("artifacts = %v, want three distinct entries", names)
	}
}

// Apply verifies before publishing, so a lock is never left pointing at
// something that does not validate.
func TestApplyRestoresTheLockWhenVerificationFails(t *testing.T) {
	root := projectRoot(t)
	app, appFiles := recipeArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, appFiles)

	l := New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)
	if err := Publish(root, l); err != nil {
		t.Fatal(err)
	}

	err := Apply(root, l, &Pinned{Request: "ghost/1.0", Artifact: EntryPath("ghost--1.0@aaaaaaaaaaaa")})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("error = %v, want ErrInvalid", err)
	}
	if _, present := l.Pins["ghost/1.0"]; present {
		t.Error("a failed Apply left its pin behind")
	}
	loaded, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Pins) != 1 || loaded.Pins["star/2.7.11b"].Paths()[0] != appPath {
		t.Fatalf("a failed Apply changed the published lock: %#v", loaded.Pins)
	}
}

func TestApplyPublishesAValidPin(t *testing.T) {
	root := projectRoot(t)
	app, appFiles := recipeArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, appFiles)

	l := New()
	if err := Apply(root, l, &Pinned{Request: "star/2.7.11b", Name: app.Name, Arch: meta.NativeArch(), Artifact: appPath}); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Pins["star/2.7.11b"].Paths()[0] != appPath {
		t.Fatalf("loaded = %#v", loaded.Pins)
	}
}

// Reconcile drops what nothing requests and reports what has no pin. It
// never invents one: choosing an artifact is an explicit act.
func TestReconcileDropsStaleAndReportsWhatNeedsPinning(t *testing.T) {
	root := projectRoot(t)
	app, appFiles := recipeArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, appFiles)

	l := New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)
	l.Pins["gone/1.0"] = pinOf(appPath)

	write(t, root, "run.sh", "#!/bin/bash\n#DEP: star/2.7.11b\n#DEP: cutadapt/5.0\n#DEP: env.img\nrun\n")
	result := scan(t, root)

	needPin := Reconcile(root, l, result)
	if _, stale := l.Pins["gone/1.0"]; stale {
		t.Error("a pin nothing requests survived")
	}
	if len(needPin) != 1 || needPin[0].Key != "cutadapt/5.0" {
		keys := make([]string, 0, len(needPin))
		for _, request := range needPin {
			keys = append(keys, request.Key)
		}
		t.Fatalf("needPin = %v, want only cutadapt/5.0", keys)
	}
}

// Records that are missing or damaged are written again from the pinned build. No other build takes the pin,
// and its broken records stop neither another pin nor keep it from being repaired later.
func TestRepairWritesRecordsAgainAndKeepsThePin(t *testing.T) {
	path, manifest := packArtifact(t, "star--2.7.11b.sqf", "star/2.7.11b", "#TYPE:app\necho star\n")
	opts := PinOptions{SearchDirs: []string{filepath.Dir(path)}}
	root := projectRoot(t)
	installed := vendor(t, root, manifest, map[string][]byte{meta.RecipeFileName: []byte("#TYPE:app\necho star\n")})
	dep, depFiles := recipeArtifact(t, "zlib/1.3", "echo zlib\n")
	depPath := vendor(t, root, dep, depFiles)
	gone, goneFiles := recipeArtifact(t, "cutadapt/5.0", "echo cutadapt\n", edge(dep))
	absent := vendor(t, root, gone, goneFiles)
	l := New()
	l.Pins["star/2.7.11b"], l.Pins["cutadapt/5.0"] = pinOf(installed), pinOf(absent)
	for _, artifact := range []string{installed, absent} {
		if err := os.WriteFile(filepath.Join(Dir(root), artifact, meta.FileName), []byte("{"), 0o664); err != nil {
			t.Fatal(err)
		}
	}
	write(t, root, "run.sh", "#!/bin/bash\n#DEP: star/2.7.11b\n#DEP: cutadapt/5.0\nrun\n")

	if needPin := Reconcile(root, l, scan(t, root)); len(needPin) != 0 || len(l.Pins) != 2 {
		t.Fatalf("needPin = %v, pins = %v, want both pins kept", needPin, l.Pins)
	}
	repaired, failed := Repair(root, l, opts)
	if !reflect.DeepEqual(repaired, []string{"star/2.7.11b"}) || len(failed) != 1 ||
		!strings.Contains(failed[0].Error(), "is not installed here") {
		t.Fatalf("repaired = %v, failed = %v", repaired, failed)
	}
	if _, err := ReadEntry(root, installed); err != nil {
		t.Errorf("the records do not verify after a repair: %v", err)
	}

	other, otherFiles := recipeArtifact(t, "samtools/1.24", "echo samtools\n")
	if err := applyEntry(root, l, "samtools/1.24", pinOf(vendor(t, root, other, otherFiles))); err != nil {
		t.Errorf("a broken pin refused another: %v", err)
	}
	if _, err := ReadEntry(root, depPath); err != nil {
		t.Errorf("the records a broken pin was built from were pruned: %v", err)
	}
	if l.Pins["cutadapt/5.0"].Paths()[0] != absent {
		t.Errorf("the broken pin moved to %v", l.Pins["cutadapt/5.0"].Paths())
	}
}

// A pin names an identity, so a file is refused whatever its extension.
// Nothing downstream could use one: restore and push both find a selected
// artifact through the image roots and the store, so a file elsewhere would
// record an identity only a rebuild could satisfy.
func TestPinRefusesAFileAsTheIdentity(t *testing.T) {
	root := projectRoot(t)
	for _, target := range []string{
		"/shared/overlays/star.sqf", "./star.sqf", "/tmp/env.img", "/tmp/base.sif", "base.sif",
	} {
		_, err := Pin(root, "star/2.7.11b", target, PinOptions{})
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "names an identity") {
			t.Errorf("Pin(%s) error = %v", target, err)
		}
	}
}

func TestPinRefusesAnEmptyRequest(t *testing.T) {
	if _, err := Pin(projectRoot(t), "  ", "abcdef", PinOptions{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("error = %v, want ErrInvalid", err)
	}
}

// Selecting an unpinnable request is refused with the marker as the remedy,
// rather than failing later inside Validate with a path complaint.
func TestPinRefusesUnpinnableRequests(t *testing.T) {
	root := t.TempDir()
	for _, request := range []string{
		PathPrefix + "/shared/lab/genome.sqf",
		PathPrefix + "../outside/tool.sqf",
		PathPrefix + "env.img",
	} {
		_, err := Pin(root, request, "sha256:"+strings.Repeat("a", 64), PinOptions{})
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("Pin(%q) = %v, want ErrInvalid", request, err)
			continue
		}
		// The refusal has to say what closes the gap, not only that it refused.
		if !strings.Contains(err.Error(), "instead") && !strings.Contains(err.Error(), "pin that") {
			t.Errorf("Pin(%q) error does not say what to do instead: %v", request, err)
		}
	}
}

// MatchPin tries the script-relative key first, so a pin already recorded
// there keeps meaning exactly that.
func TestMatchPinPrefersTheScriptRelativeKeyWhenBothArePinned(t *testing.T) {
	l := New()
	l.Pins[PathPrefix+"steps1/xxx.sqf"] = pinOf("provenance/nested--1@def")
	l.Pins[PathPrefix+"xxx.sqf"] = pinOf("provenance/root--1@abc")
	request := Request{Key: PathPrefix + "steps1/xxx.sqf", Fallback: PathPrefix + "xxx.sqf", Kind: KindPath, Path: "steps1/xxx.sqf", Scripts: []string{"steps1/run.sh"}}

	key, entry, ok := MatchPin(l, nil, request)
	if !ok || key != PathPrefix+"steps1/xxx.sqf" || entry.Paths()[0] != "provenance/nested--1@def" {
		t.Errorf("MatchPin = (%q, %#v, %v), want the script-relative key preferred", key, entry, ok)
	}
}

// A pin recorded only under the root-relative key still answers the declaration.
func TestMatchPinFallsBackToTheRootRelativeKey(t *testing.T) {
	l := New()
	l.Pins[PathPrefix+"xxx.sqf"] = pinOf("provenance/tool--1@abc")
	request := Request{Key: PathPrefix + "steps1/xxx.sqf", Fallback: PathPrefix + "xxx.sqf", Kind: KindPath, Path: "steps1/xxx.sqf", Scripts: []string{"steps1/run.sh"}}

	key, entry, ok := MatchPin(l, nil, request)
	if !ok || key != PathPrefix+"xxx.sqf" || entry.Paths()[0] != "provenance/tool--1@abc" {
		t.Errorf("MatchPin = (%q, %#v, %v), want the root-relative fallback", key, entry, ok)
	}
}

// Nothing pinned under any candidate is an ordinary miss, not a crash.
func TestMatchPinFalseWhenNothingAnswers(t *testing.T) {
	l := New()
	request := Request{Key: PathPrefix + "steps1/xxx.sqf", Fallback: PathPrefix + "xxx.sqf", Kind: KindPath, Path: "steps1/xxx.sqf", Scripts: []string{"steps1/run.sh"}}

	if _, _, ok := MatchPin(l, nil, request); ok {
		t.Fatal("MatchPin found a pin that was never set")
	}
}

// A KindName request has no ambiguity to offer: MatchPin degenerates to an
// ordinary single-key lookup.
func TestMatchPinHasOneCandidateForAName(t *testing.T) {
	l := New()
	l.Pins["star/2.7.11b"] = pinOf("provenance/star--2.7.11b@abc")
	request := Request{Key: "star/2.7.11b", Kind: KindName}

	key, _, ok := MatchPin(l, nil, request)
	if !ok || key != "star/2.7.11b" {
		t.Errorf("MatchPin = (%q, ok=%v), want the name's own key", key, ok)
	}
}

// A loose name has no pin of its own, so the lock still has to pin it. A run mounts the newest pin it admits.
func TestALooseNameBorrowsAPinOnlyInARun(t *testing.T) {
	l := New()
	l.Pins["openjdk/17.0.15"] = pinOf("provenance/openjdk--17.0.15@abc")
	l.Pins["openjdk/17.0.18"] = pinOf("provenance/openjdk--17.0.18@def")
	l.Pins["openjdk/16.0.2"] = pinOf("provenance/openjdk--16.0.2@ghi")
	dep, err := module.ParseDep("openjdk/17")
	if err != nil {
		t.Fatal(err)
	}
	request := Request{Key: "openjdk/17", Kind: KindName, Dep: dep}

	if key, _, ok := MatchPin(l, nil, request); ok {
		t.Errorf("MatchPin = %q, want another line's pin not to answer", key)
	}
	key, entry, ok := MatchPinFor(l, nil, request, "")
	if !ok || key != "openjdk/17.0.18" || entry.Paths()[0] != "provenance/openjdk--17.0.18@def" {
		t.Errorf("MatchPinFor = (%q, %#v, %v), want the newest satisfying pin openjdk/17.0.18", key, entry, ok)
	}
}

// A request that writes a version in full takes another line's pin of that version, with a range or without.
func TestMatchPinForTakesAnExactVersionWithARange(t *testing.T) {
	l := New()
	l.Pins["samtools/1.22"] = pinOf("provenance/samtools--1.22@abc")
	l.Pins["samtools/1.22.1"] = pinOf("provenance/samtools--1.22.1@def")
	dep, err := module.ParseDep("samtools/1.22 min=1.10")
	if err != nil {
		t.Fatal(err)
	}
	request := Request{Key: "samtools/1.22 min=1.10", Kind: KindName, Dep: dep}

	key, _, ok := MatchPinFor(l, nil, request, "")
	if !ok || key != "samtools/1.22" {
		t.Errorf("MatchPinFor = (%q, ok=%v), want samtools/1.22", key, ok)
	}
}

// An exact name request with nothing pinned under its own key gains nothing
// from a same-named pin at a different, non-admitted version.
func TestMatchPinExactNameDoesNotMatchADifferentVersion(t *testing.T) {
	l := New()
	l.Pins["star/2.7.10"] = pinOf("provenance/star--2.7.10@abc")
	dep, err := module.ParseDep("star/2.7.11b")
	if err != nil {
		t.Fatal(err)
	}
	request := Request{Key: "star/2.7.11b", Kind: KindName, Dep: dep}

	if _, _, ok := MatchPin(l, nil, request); ok {
		t.Error("MatchPin should not match an exact request against an unrelated version")
	}
}

// pinFirstCandidate pins the root-relative file when the script-relative one
// does not exist, and records the key that answered.
func TestPinFirstCandidateFallsBackToTheRootRelativeFile(t *testing.T) {
	root := t.TempDir()
	built, manifest := packArtifact(t, "xxx.sqf", "testdata/tool", "recipe")
	dest := filepath.Join(root, "xxx.sqf")
	data, err := os.ReadFile(built)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, data, 0o664); err != nil {
		t.Fatal(err)
	}

	request := Request{Key: PathPrefix + "steps1/xxx.sqf", Fallback: PathPrefix + "xxx.sqf", Kind: KindPath, Path: "steps1/xxx.sqf", Scripts: []string{"steps1/run.sh"}}
	pinned, err := pinFirstCandidate(root, request, PinOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if pinned.Request != PathPrefix+"xxx.sqf" {
		t.Errorf("Request = %q, want the root-relative key", pinned.Request)
	}
	if pinned.Name != manifest.Name {
		t.Errorf("Name = %q, want %q", pinned.Name, manifest.Name)
	}
	if pinned.Shadowed != "" {
		t.Errorf("Shadowed = %q, want none: only one file exists", pinned.Shadowed)
	}
}

// The script-relative candidate wins when a real file answers there too.
func TestPinFirstCandidatePrefersTheScriptRelativeFile(t *testing.T) {
	root := t.TempDir()
	rootBuilt, _ := packArtifact(t, "xxx.sqf", "testdata/root-tool", "root-recipe")
	nestedBuilt, nestedManifest := packArtifact(t, "xxx.sqf", "testdata/nested-tool", "nested-recipe")

	for _, pair := range []struct{ built, dest string }{
		{rootBuilt, filepath.Join(root, "xxx.sqf")},
		{nestedBuilt, filepath.Join(root, "steps1", "xxx.sqf")},
	} {
		if err := os.MkdirAll(filepath.Dir(pair.dest), 0o775); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(pair.built)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pair.dest, data, 0o664); err != nil {
			t.Fatal(err)
		}
	}

	request := Request{Key: PathPrefix + "steps1/xxx.sqf", Fallback: PathPrefix + "xxx.sqf", Kind: KindPath, Path: "steps1/xxx.sqf", Scripts: []string{"steps1/run.sh"}}
	pinned, err := pinFirstCandidate(root, request, PinOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if pinned.Request != PathPrefix+"steps1/xxx.sqf" {
		t.Errorf("Request = %q, want the script-relative key preferred", pinned.Request)
	}
	if pinned.Name != nestedManifest.Name {
		t.Errorf("Name = %q, want the script's file %q", pinned.Name, nestedManifest.Name)
	}
	if pinned.Shadowed != PathPrefix+"xxx.sqf" {
		t.Errorf("Shadowed = %q, want the root file reported as ambiguous", pinned.Shadowed)
	}
}

// Two steps that each write `x.sqf` beside their script get a pin each, and each
// script finds the pin for its own file.
func TestPinAllPinsTheSameTextOnceForEachStep(t *testing.T) {
	root := projectRoot(t)
	for _, step := range []string{"step1", "step2"} {
		built, _ := packArtifact(t, "x.sqf", "testdata/"+step, step+"-recipe")
		data, err := os.ReadFile(built)
		if err != nil {
			t.Fatal(err)
		}
		write(t, root, step+"/run.sh", "#!/bin/bash\n#DEP: x.sqf\nrun\n")
		write(t, root, step+"/x.sqf", string(data))
	}

	l := New()
	needPin := Reconcile(root, l, scan(t, root))
	if len(needPin) != 2 {
		t.Fatalf("needPin = %d requests, want one per step", len(needPin))
	}
	if _, failed := PinAll(root, l, needPin, PinOptions{}); len(failed) != 0 {
		t.Fatalf("PinAll failed: %v", failed)
	}

	for _, request := range scan(t, root).Requests {
		step := strings.TrimSuffix(request.Scripts[0], "/run.sh")
		key, _, ok := MatchPin(l, nil, request)
		if !ok || key != PathPrefix+step+"/x.sqf" {
			t.Errorf("%s: MatchPin = (%q, %v), want its own file", step, key, ok)
		}
	}
}

// Re-pinning a name at a new identity leaves the artifact it replaces on disk
// until Publish prunes it, which must not refuse the pin.
func TestApplyEntryRepinsAtANewIdentity(t *testing.T) {
	root := projectRoot(t)
	oldManifest, oldFiles := recipeArtifact(t, "ubuntu24/base", "echo old\n")
	oldPath := vendor(t, root, oldManifest, oldFiles)
	l := New()
	l.Pins[BaseKey] = manualPinOf(oldPath)

	newManifest, newFiles := recipeArtifact(t, "ubuntu24/base", "echo new\n")
	newPath := vendor(t, root, newManifest, newFiles)
	if err := applyEntry(root, l, BaseKey, manualPinOf(newPath)); err != nil {
		t.Fatalf("re-pin refused: %v", err)
	}

	if l.Pins[BaseKey].Paths()[0] != newPath {
		t.Errorf("pin = %s, want %s", l.Pins[BaseKey].Paths()[0], newPath)
	}
	if _, err := os.Stat(filepath.Join(Dir(root), oldPath)); !os.IsNotExist(err) {
		t.Errorf("the replaced entry survived: %v", err)
	}
	if _, problems := Verify(root, l); len(problems) > 0 {
		t.Errorf("the lock does not verify after the re-pin:\n%s", problemText(problems))
	}
}

// An installed image that does not verify is not reported as missing: the refusal says why it cannot be pinned.
func TestResolveByNameSaysWhyAnInstalledImageCannotBePinned(t *testing.T) {
	path, _ := packArtifactStoring(t, "star--2.7.11b.sqf", "star/2.7.11b", "#TYPE:app\necho one\n", "#TYPE:app\necho two\n")
	_, _, err := resolveByName("star/2.7.11b", PinOptions{SearchDirs: []string{filepath.Dir(path)}})
	if !errors.Is(err, ErrNoCandidate) || !strings.Contains(err.Error(), "installed but cannot be pinned") || !strings.Contains(err.Error(), "derives identity") {
		t.Errorf("err = %v", err)
	}
}

// A shorter version prefix names no build. The error lists the installed versions it could mean.
func TestResolveByNameExplainsAPartialVersion(t *testing.T) {
	path, _ := packArtifact(t, "star--2.7.11b.sqf", "star/2.7.11b", "#TYPE:app\necho one\n")
	opts := PinOptions{SearchDirs: []string{filepath.Dir(path)}}

	_, _, err := resolveByName("star/2.7", opts)
	if !errors.Is(err, ErrNoCandidate) || !strings.Contains(err.Error(), "star/2.7 is not a full version. Installed: star/2.7.11b") {
		t.Errorf("partial version: %v", err)
	}
	if _, _, err := resolveByName("star/3", opts); !errors.Is(err, ErrNoCandidate) || !strings.Contains(err.Error(), "star/3 is not installed") {
		t.Errorf("unrelated version: %v", err)
	}
	if _, _, err := resolveByName("star/2.7.11b", opts); err != nil {
		t.Errorf("full version: %v", err)
	}
}

// A pin no script declares is stale. The base pin and a manual pin never are.
func TestStalePins(t *testing.T) {
	l := New()
	l.Pins["samtools/1.24"] = PinEntry{Artifacts: map[string]string{"amd64": "x"}}
	l.Pins["star/2.7.11b"] = PinEntry{Artifacts: map[string]string{"amd64": "y"}}
	l.Pins["build-essential"] = PinEntry{Artifacts: map[string]string{"amd64": "z"}, Manual: true}
	l.Pins[BaseKey] = PinEntry{Artifacts: map[string]string{"amd64": "b"}}
	result := &ScanResult{Requests: []Request{{Key: "samtools/1.24", Kind: KindName}}}

	if got := StalePins(l, result); !reflect.DeepEqual(got, []string{"star/2.7.11b"}) {
		t.Fatalf("StalePins = %v, want only the pin no script declares", got)
	}
	Reconcile(t.TempDir(), l, result)
	if _, still := l.Pins["star/2.7.11b"]; still {
		t.Error("Reconcile kept a stale pin")
	}
	if _, kept := l.Pins["build-essential"]; !kept {
		t.Error("Reconcile dropped a manual pin")
	}
}

// A short name finds a pin written under the project's distro, and one that matches as written never does.
func TestMatchPinForReadsAShortNameUnderTheDistro(t *testing.T) {
	l := New()
	l.Pins["ubuntu24/r/4.6.1"] = pinOf("provenance/ubuntu24--r--4.6.1@abc")
	l.Pins["samtools/1.24"] = pinOf("provenance/samtools--1.24@def")
	request := func(key string) Request {
		dep, err := module.ParseDep(key)
		if err != nil {
			t.Fatal(err)
		}
		return Request{Key: key, Kind: KindName, Dep: dep}
	}

	for key, want := range map[string]string{
		"r/4.6.1":       "ubuntu24/r/4.6.1", // the full version, short form
		"r/4.6":         "ubuntu24/r/4.6.1", // a partial version, short form
		"r":             "ubuntu24/r/4.6.1",
		"samtools/1":    "samtools/1.24", // matches as written
		"samtools/1.24": "samtools/1.24",
	} {
		if got, _, ok := MatchPinFor(l, nil, request(key), "ubuntu24"); !ok || got != want {
			t.Errorf("MatchPinFor(%q) = %q, %v, want %q", key, got, ok, want)
		}
	}
	if _, _, ok := MatchPinFor(l, nil, request("r/4.6.1"), ""); ok {
		t.Error("with no distro the short form matched a pin written under one")
	}
	if _, _, ok := MatchPinFor(l, nil, request("r/4.7"), "ubuntu24"); ok {
		t.Error("a version no pin admits matched")
	}
	other := request("ubuntu24/r/4.6.1")
	if got, _, ok := MatchPinFor(l, nil, other, "debian12"); !ok || got != "ubuntu24/r/4.6.1" {
		t.Errorf("a distro-qualified name was matched as written: %q, %v", got, ok)
	}
}

// A refused range is reported as the whole line, and says whether another release is installed.
func TestResolveByNameReportsTheWholeRange(t *testing.T) {
	path, _ := packArtifact(t, "samtools--1.24.sqf", "samtools/1.24", "#TYPE:app\necho one\n")
	opts := PinOptions{SearchDirs: []string{filepath.Dir(path)}}
	for request, want := range map[string]string{
		"samtools min=1.20": "samtools min=1.20 is not a full version. Installed: samtools/1.24",
		"samtools min=1.30": "no installed release satisfies samtools min=1.30. Installed: samtools/1.24",
		"bcftools min=1.30": "bcftools min=1.30 is not installed",
	} {
		_, _, err := resolveByName(request, opts)
		if !errors.Is(err, ErrNoCandidate) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", request, err, want)
		}
	}
}

// A relative file that cannot be pinned is reported by the file that is there, and one in neither place is reported as missing from both.
func TestPinAllReportsTheFileItFound(t *testing.T) {
	root := projectRoot(t)
	write(t, root, "step01/run.sh", "#!/bin/bash\n#DEP: bad.sqf\n#DEP: gone.sqf\nrun\n")
	write(t, root, "step01/bad.sqf", "not an overlay\n")

	l := New()
	_, failed := PinAll(root, l, Reconcile(root, l, scan(t, root)), PinOptions{})
	if len(failed) != 2 {
		t.Fatalf("failed = %v, want both", failed)
	}
	if got := failed[0].Error(); !strings.Contains(got, filepath.Join("step01", "bad.sqf")) {
		t.Errorf("a file that is there: %s", got)
	}
	if got := failed[1].Error(); !strings.Contains(got, "no file at step01/gone.sqf or gone.sqf") {
		t.Errorf("a file in neither place: %s", got)
	}
}

// A pin of another type does not answer a line, and the next pin the name completes to does.
func TestMatchPinPassesOverAnotherType(t *testing.T) {
	l := New()
	l.Pins["r/4.4.3"] = pinOf("provenance/app")
	l.Pins["ubuntu24/r/4.4.3"] = pinOf("provenance/os")
	v := &Verified{Entries: map[string]*Entry{
		"provenance/app": {Manifest: meta.Manifest{Type: artifact.TypeApp}},
		"provenance/os":  {Manifest: meta.Manifest{Type: artifact.TypeOS}},
	}}
	request, reason := ParseDeclaration("r/4.4.3 type=os")
	if reason != "" {
		t.Fatal(reason)
	}
	if key, _, ok := MatchPin(l, v, request); ok {
		t.Errorf("MatchPin = %q, want the line's own key not to answer", key)
	}
	if key, _, ok := MatchPinFor(l, v, request, "ubuntu24"); !ok || key != "ubuntu24/r/4.4.3" {
		t.Errorf("MatchPinFor = %q, %v", key, ok)
	}
	if _, _, ok := MatchPinFor(l, v, request, ""); ok {
		t.Error("a pin of another type answered")
	}
}

func TestPinRefusesAnotherType(t *testing.T) {
	path, _ := packArtifact(t, "samtools--1.24.sqf", "samtools/1.24", "#TYPE:app\necho one\n")
	_, err := Pin(projectRoot(t), "samtools/1.24 type=os", "", PinOptions{SearchDirs: []string{filepath.Dir(path)}})
	if !errors.Is(err, ErrNoCandidate) || !strings.Contains(err.Error(), "is type=app, not type=os") {
		t.Errorf("error = %v", err)
	}
}

// Pinning many declarations reads each vendored entry once, not once per pin.
func TestPinAllReadsEachEntryOnce(t *testing.T) {
	root := projectRoot(t)
	const pins = 6
	for i := range pins {
		step := "step" + strconv.Itoa(i)
		built, _ := packArtifact(t, "x.sqf", "bench/"+step, step+"-recipe")
		data, err := os.ReadFile(built)
		if err != nil {
			t.Fatal(err)
		}
		write(t, root, step+"/run.sh", "#!/bin/bash\n#DEP: x.sqf\nrun\n")
		write(t, root, step+"/x.sqf", string(data))
	}

	l := New()
	needPin := Reconcile(root, l, scan(t, root))
	reads := countEntryReads(t)
	if _, failed := PinAll(root, l, needPin, PinOptions{}); len(failed) != 0 {
		t.Fatalf("PinAll failed: %v", failed)
	}
	total := 0
	for relative, count := range reads {
		total += count
		if count != 1 {
			t.Errorf("%s read %d times", relative, count)
		}
	}
	if total != pins {
		t.Errorf("read %d entries for %d pins, want one each", total, pins)
	}
	if _, problems := Verify(root, l); len(problems) != 0 {
		t.Errorf("the lock does not verify:\n%s", problemText(problems))
	}
}

// The distro a base pin names comes from its own entry, however many others the lock holds.
func TestBaseDistroReadsOnlyTheBasePinsEntry(t *testing.T) {
	root := projectRoot(t)
	base, baseFiles := recipeArtifact(t, "rocky9/base", "echo base\n")
	basePath := vendor(t, root, base, baseFiles)
	l := New()
	l.Pins[BaseKey] = pinOf(basePath)
	for _, name := range []string{"zlib/1.3", "bwa/0.7", "star/2.7"} {
		app, files := recipeArtifact(t, name, "echo "+name+"\n")
		l.Pins[name] = pinOf(vendor(t, root, app, files))
	}

	reads := countEntryReads(t)
	if got := BaseDistro(root, l.Pins[BaseKey]); got != "rocky9" {
		t.Errorf("BaseDistro = %q, want rocky9", got)
	}
	if len(reads) != 1 || reads[basePath] != 1 {
		t.Errorf("read %v, want only %s once", reads, basePath)
	}
}

func TestBaseDistroIsEmptyWhenNoEntryReads(t *testing.T) {
	root := projectRoot(t)
	if got := BaseDistro(root, pinOf(EntryPath("ghost--base@aaaaaaaaaaaa"))); got != "" {
		t.Errorf("BaseDistro = %q, want empty for an entry that is not there", got)
	}
	if got := BaseDistro(root, PinEntry{}); got != "" {
		t.Errorf("BaseDistro = %q, want empty for a pin with no artifact", got)
	}
}

// Pinning looks in the project's own images directory before the configured roots.
func TestPinOptionsSearchTheProject(t *testing.T) {
	root := t.TempDir()
	if got := (PinOptions{}).within(root).SearchDirs; len(got) == 0 || got[0] != ImagesPath(root) {
		t.Errorf("search dirs = %v", got)
	}
}
