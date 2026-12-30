package restore

import (
	"context"
	"errors"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/capsule"
	"github.com/condatainer/condatainer/internal/artifact/compare"
	"github.com/condatainer/condatainer/internal/artifact/key"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/store"
)

// A project whose artifacts are all present acquires nothing and reports each
// one as adopted. This is the ordinary re-run, and it must touch no build.
func TestRunAdoptsWithoutBuilding(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, "echo star\n")

	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)

	report, err := Run(context.Background(), root, l, Options{lookup: installed("star/2.7.11b")})
	if err != nil {
		t.Fatal(err)
	}
	if !report.Complete() {
		t.Fatalf("report = %#v", report)
	}
	if len(report.Results) != 1 {
		t.Fatalf("results = %#v, want one", report.Results)
	}
	result := report.Results[0]
	if result.Outcome != OutcomeAdopted || result.Verdict != compare.Exact {
		t.Errorf("result = %#v, want an exact adoption", result)
	}
	if result.Path == "" {
		t.Error("an adopted result has no path")
	}
}

// An equivalent adoption is reported as a substitution, with both identities.
func TestRunReportsAnEquivalentAdoption(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, "echo star\n")

	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)

	report, err := Run(context.Background(), root, l, Options{lookup: substitute("star/2.7.11b")})
	if err != nil {
		t.Fatal(err)
	}
	result := report.Results[0]
	if result.Verdict != compare.Equivalent {
		t.Errorf("verdict = %q, want equivalent", result.Verdict)
	}
	if result.Identity.Empty() || result.Found.Empty() || result.Identity == result.Found {
		t.Errorf("result = %#v, want both identities reported", result)
	}
}

// Planning failures stop a restore before it acquires anything.
func TestRunStopsOnAPlanningProblem(t *testing.T) {
	root := projectRoot(t)
	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf("provenance/missing--1.0@abc123456789")

	report, err := Run(context.Background(), root, l, Options{lookup: nothingInstalled})
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("err = %v, want ErrIncomplete", err)
	}
	if len(report.Problems) == 0 {
		t.Error("no problem was reported")
	}
	if len(report.Results) != 0 || len(report.Failures) != 0 {
		t.Errorf("a rejected plan produced work: %#v", report)
	}
}

// A recorded remote is not silently rebuilt: the fetch is an acquisition this
// build cannot perform, and --no-prebuilt is how a caller asks to build from source.
func TestRunFailsAFetchRatherThanRebuildingSilently(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, "echo star\n")

	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)
	digest := "sha256:" + strings.Repeat("a", 64)
	// A loopback host so resolution fails locally: this asserts what a fetch does
	// when no location serves the artifact, not what any real registry answers.
	if err := l.AddRemote(appPath, lock.Remote{Repository: "127.0.0.1:1/x/star", ManifestDigest: digest}); err != nil {
		t.Fatal(err)
	}

	report, err := Run(context.Background(), root, l, Options{lookup: nothingInstalled})
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("err = %v, want ErrIncomplete", err)
	}
	if len(report.Failures) != 1 {
		t.Fatalf("failures = %#v, want one", report.Failures)
	}
	if !strings.Contains(report.Failures[0].Reason, "--no-prebuilt") {
		t.Errorf("failure does not name the remedy: %q", report.Failures[0].Reason)
	}
}

// A cancelled context stops the loop rather than running the next build.
func TestRunHonoursCancellation(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, "echo star\n")

	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Run(ctx, root, l, Options{lookup: installed("star/2.7.11b")}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// Edge order is the contract: a rebuild re-derives its edges from what it
// mounts, so the paths must arrive in the manifest's own order.
func TestDependencyPathsFollowManifestOrder(t *testing.T) {
	first := newArtifact(t, "aaa/1.0", "echo a\n")
	second := newArtifact(t, "zzz/1.0", "echo z\n")
	entry := &lock.Entry{Manifest: meta.Manifest{
		Name:         "index/1.0",
		Dependencies: []meta.Dependency{edge(second), edge(first)},
	}}
	available := map[string]string{
		lock.EntryPath(entryName(second)): "/images/zzz.sqf",
		lock.EntryPath(entryName(first)):  "/images/aaa.sqf",
	}

	deps, err := dependencyPaths(entry, available)
	if err != nil {
		t.Fatal(err)
	}
	if len(deps) != 2 || deps[0].Name != "zzz/1.0" || deps[1].Name != "aaa/1.0" {
		t.Fatalf("deps = %#v, want the manifest's order, not sorted", deps)
	}
	if deps[0].Path != "/images/zzz.sqf" || deps[1].Path != "/images/aaa.sqf" {
		t.Errorf("paths did not follow their edges: %#v", deps)
	}
}

// Nothing is resolved by name: a dependency that was not restored first is an
// error, never a lookup.
func TestDependencyPathsRefuseAnUnrestoredDependency(t *testing.T) {
	dep := newArtifact(t, "zlib/1.3", "echo zlib\n")
	entry := &lock.Entry{Manifest: meta.Manifest{
		Name: "index/1.0", Dependencies: []meta.Dependency{edge(dep)},
	}}
	if _, err := dependencyPaths(entry, map[string]string{}); err == nil {
		t.Fatal("a missing dependency path was accepted")
	}
}

func TestPlaceAtPublishesByRename(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "built.sqf")
	if err := os.WriteFile(output, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(dir, "overlays", "tool.sqf")

	got, err := placeAt(context.Background(), destination, output)
	if err != nil {
		t.Fatal(err)
	}
	if got != destination {
		t.Fatalf("placeAt = %q, want %q", got, destination)
	}
	if data, err := os.ReadFile(destination); err != nil || string(data) != "payload" {
		t.Errorf("destination = %q, %v", data, err)
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Error("the staged file survived the rename")
	}
}

// A symlink points somewhere the project does not describe, so replacing what
// it targets would write outside the checkout.
func TestPlaceAtRefusesASymlink(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "built.sqf")
	if err := os.WriteFile(output, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "real.sqf")
	if err := os.WriteFile(outside, []byte("someone else's"), 0o644); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(dir, "tool.sqf")
	if err := os.Symlink(outside, destination); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if _, err := placeAt(context.Background(), destination, output); err == nil {
		t.Fatal("a symlinked destination was overwritten")
	}
	if data, _ := os.ReadFile(outside); string(data) != "someone else's" {
		t.Error("the symlink target was modified")
	}
}

func TestPlaceAtRefusesANonRegularDestination(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "built.sqf")
	if err := os.WriteFile(output, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(dir, "tool.sqf")
	if err := os.MkdirAll(destination, 0o775); err != nil {
		t.Fatal(err)
	}
	if _, err := placeAt(context.Background(), destination, output); err == nil {
		t.Fatal("a directory was accepted as a destination")
	}
}

// Asked answers make an interactive rebuild plannable; without them the plan
// refuses, because there is no terminal inside a restore.
func TestAnswersMakeAnInteractiveRebuildPlannable(t *testing.T) {
	root := projectRoot(t)
	recipe := "#INPUT: rel arch=amd64,arm64 prompt='paste the release link'\necho build\n"
	app := newArtifact(t, "star/2.7.11b", recipe)
	app.Source.RequiresInput = true
	appPath := vendor(t, root, app, recipe)

	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)

	if plan := Compute(root, l, Options{lookup: nothingInstalled}); plan.Complete() {
		t.Fatal("an interactive rebuild was planned with no answers")
	}
	plan := Compute(root, l, Options{lookup: nothingInstalled,
		Answers: map[string][]string{appPath: {"https://vendor.invalid/rel.tar.gz"}}})
	if !plan.Complete() {
		t.Fatalf("problems: %v", plan.Problems)
	}
}

// The locked build entry point is reached with the vendored bytes and the
// supplied paths, so a restore cannot quietly consult the catalog.
func TestRebuildUsesTheVendoredSources(t *testing.T) {
	root := projectRoot(t)
	recipe := "#TYPE: app\necho star\n"
	app := newArtifact(t, "star/2.7.11b", recipe)
	appPath := vendor(t, root, app, recipe)

	verified, problems := lock.Verify(root, mustLock(appPath))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	sources := verified.Entries[appPath].Sources
	if got := string(sources[meta.RecipeFileName]); got != recipe {
		t.Fatalf("vendored recipe = %q, want it verbatim", got)
	}

	object, err := build.NewLockedObject(context.Background(), build.LockedSpec{
		Manifest: verified.Entries[appPath].Manifest,
		Sources:  sources,
		Output:   filepath.Join(t.TempDir(), "out.sqf"),
		TmpRoot:  t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if object.NameVersion() != "star/2.7.11b" {
		t.Errorf("name = %q", object.NameVersion())
	}
}

// A substitute built from another download names that input, not a key.
func TestVerifyNamesTheInputThatDiffers(t *testing.T) {
	const recipe = "echo star\n"
	sources := key.Sources{meta.RecipeFileName: []byte(recipe)}
	built := func(download string) meta.Manifest {
		manifest := newArtifact(t, "star/2.7.11b", recipe)
		manifest.Source.Inputs = []meta.InputFile{{Name: "gtf", SHA256: strings.Repeat(download, 64)}}
		derived, err := key.Generate(manifest, sources)
		if err != nil {
			t.Fatal(err)
		}
		manifest.Keys = derived.Keys()
		return manifest
	}

	root := projectRoot(t)
	entry, err := lock.ReadEntry(root, vendor(t, root, built("a"), recipe))
	if err != nil {
		t.Fatal(err)
	}

	image := packImage(t, built("b"), recipe)

	verdict, diffs, err := verify(entry, image, MatchEquivalence)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"input:gtf: aaaaaaaaaaaa -> bbbbbbbbbbbb"}
	if verdict != compare.Equivalent || !slices.Equal(diffs, want) {
		t.Errorf("verdict = %s, diffs = %q, want equivalent, %q", verdict, diffs, want)
	}

	// A result from another download is accepted as equivalent under MatchEquivalence, and refused under MatchIdentity.
	verdict, diffs, err = verify(entry, image, MatchIdentity)
	if err != nil {
		t.Fatal(err)
	}
	if verdict != compare.Different || !slices.Contains(diffs, "the rebuild is equivalent but not identical, and the project requires identity") {
		t.Errorf("identity: verdict = %s, diffs = %q, want it refused", verdict, diffs)
	}

	// The same download is the locked build under both.
	same := packImage(t, built("a"), recipe)
	for _, match := range []Match{MatchEquivalence, MatchIdentity} {
		if verdict, diffs, err := verify(entry, same, match); err != nil || verdict != compare.Exact || len(diffs) != 0 {
			t.Errorf("%s with the same download: verdict = %s, diffs = %q, err = %v", match, verdict, diffs, err)
		}
	}
}

// packImage packs a .sqf recording manifest and recipe, whose runtime.json sets env.
//   - The test is skipped when the host cannot build or read a .sqf.
func packImage(t *testing.T, manifest meta.Manifest, recipe string, env ...meta.EnvVar) string {
	t.Helper()
	for _, tool := range []string{"mksquashfs", "unsquashfs"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not available", tool)
		}
	}
	staging := t.TempDir()
	dir := filepath.Join(staging, meta.DirName)
	if err := meta.StageRuntime(dir, meta.Runtime{
		SchemaVersion: meta.SchemaVersion, Name: manifest.Name, Type: manifest.Type,
		Platform: meta.NativePlatform(), Prefix: meta.Prefix(manifest.Name, manifest.Type), Env: env,
	}); err != nil {
		t.Fatal(err)
	}
	if err := meta.StageManifest(dir, manifest); err != nil {
		t.Fatal(err)
	}
	if err := meta.StageBytes(dir, meta.RecipeFileName, []byte(recipe)); err != nil {
		t.Fatal(err)
	}
	image := filepath.Join(t.TempDir(), "image.sqf")
	pack := exec.Command("mksquashfs", staging, image, "-no-progress", "-noappend", "-quiet", "-no-xattrs")
	if out, err := pack.CombinedOutput(); err != nil {
		t.Fatalf("mksquashfs: %v\n%s", err, out)
	}
	return image
}

// A new overlay goes into the chosen layer: under its name, or in its store beside a build that has the name. With no layer chosen, the latter goes to the project.
func TestInstallUsesTheChosenImagesDir(t *testing.T) {
	const recipe = "echo star\n"
	manifest := newArtifact(t, "star/2.7.11b", recipe)
	root := projectRoot(t)
	entry, err := lock.ReadEntry(root, vendor(t, root, manifest, recipe))
	if err != nil {
		t.Fatal(err)
	}
	built := packImage(t, entry.Manifest, recipe)
	for _, tc := range []struct {
		layer     config.DataLayer
		storeOnly bool
		in        string // "dir", "dir store" or "project store"
	}{
		{config.LayerUser, false, "dir"},
		{config.LayerUser, true, "dir store"},
		{"", false, "dir"},
		{"", true, "project store"},
	} {
		dir := t.TempDir()
		want := map[string]string{"dir": dir, "dir store": filepath.Join(dir, store.DirName),
			"project store": filepath.Join(lock.ImagesPath(root), store.DirName)}[tc.in]
		step := Step{Name: "star/2.7.11b", StoreOnly: tc.storeOnly}
		opts := Options{ImagesDir: dir, Layer: tc.layer}
		held, _, err := reserve(root, entry, step, opts)
		if err != nil {
			t.Fatal(err)
		}
		if got := filepath.Dir(held.path); got != want {
			t.Errorf("%+v: a job is to publish in %s, want %s", tc, got, want)
		}
		held.release()
		candidate, err := install(root, entry, step, opts, built)
		if err != nil {
			t.Fatal(err)
		}
		if got := filepath.Dir(candidate.Path); got != want {
			t.Errorf("%+v: installed in %s, want %s", tc, got, want)
		}
	}
}

// A plan says which new builds are installed into the project.
func TestMarkProject(t *testing.T) {
	root, dir := projectRoot(t), t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "star--2.7.sqf"), nil, 0o664); err != nil {
		t.Fatal(err)
	}
	steps := func() []Step {
		return []Step{
			{Name: "star/2.7", Action: ActionBuild, Direct: true},
			{Name: "salmon/1.0", Action: ActionFetch, Direct: true},
			{Name: "star/2.7", Action: ActionBuild, Direct: true, Destination: "env.sqf"},
			{Name: "star/2.7", Action: ActionAdopt, Direct: true},
		}
	}
	for layer, want := range map[config.DataLayer][]bool{
		"":                  {true, false, false, false},
		config.LayerUser:    {false, false, false, false},
		config.LayerProject: {true, true, false, false},
	} {
		got := steps()
		markProject(root, got, Options{Layer: layer, SearchDirs: []string{dir}})
		for i := range got {
			if got[i].InProject != want[i] {
				t.Errorf("layer %q, step %d: InProject = %t, want %t", layer, i, got[i].InProject, want[i])
			}
		}
	}

	// A project that cannot be written keeps none.
	if os.Geteuid() == 0 {
		return
	}
	lockDir := lock.Dir(root)
	if err := os.Chmod(lockDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(lockDir, 0o775) }) //nolint:errcheck
	got := steps()
	markProject(root, got, Options{SearchDirs: []string{dir}})
	if got[0].InProject || (Options{}).storeOptions(root, got[0], meta.KeyRef{}).TakenToProject {
		t.Error("a read-only project was chosen")
	}
}

// An image that yields no keys is still a file a restore would destroy.
func TestAnImageWithNoKeysOccupiesItsPath(t *testing.T) {
	const recipe = "echo tool\n"
	image := packImage(t, newArtifact(t, "tool/1.0", recipe), recipe, meta.EnvVar{Key: "TOOL", Value: "edited"})
	if got := occupantAt(image); got != "a file with no verifiable keys" {
		t.Errorf("occupant = %q", got)
	}
}

func mustLock(artifactPath string) *lock.Lock {
	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(artifactPath)
	return l
}

func entryName(manifest meta.Manifest) string {
	return capsule.EntryName(manifest.Name, manifest.Keys.Identity.Digest())
}

// A closure node no pin names is scaffolding: it exists so its dependent
// can be built and is discarded with the restore.
func TestIsTransientFollowsWhatAskedForTheArtifact(t *testing.T) {
	for _, tc := range []struct {
		name string
		step Step
		opts Options
		want bool
	}{
		{"BuildInput", Step{}, Options{}, true},
		{"SelectedByName", Step{Direct: true}, Options{}, false},
		{"SelectedAtAPath", Step{Direct: true, Destination: "overlays/x.sqf"}, Options{}, false},
		{"KeptOnRequest", Step{}, Options{KeepBuildDeps: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isTransient(tc.step, tc.opts); got != tc.want {
				t.Fatalf("isTransient = %v, want %v", got, tc.want)
			}
		})
	}
}

// Blockage names the artifact that actually failed and propagates down a chain,
// so one broken dependency reads as one cause rather than one per artifact.
func TestBlockedByNamesTheRootCause(t *testing.T) {
	stopped := map[string]string{"a": "a"}
	step := Step{Artifact: "b", Action: ActionBuild, DependsOn: []string{"a"}}
	if got := blockedBy(step, stopped, func(string) bool { return false }); got != "a" {
		t.Fatalf("blockedBy = %q, want the failed artifact", got)
	}

	// b is now blocked by a; c depends on b and must still report a.
	stopped["b"] = "a"
	deeper := Step{Artifact: "c", Action: ActionBuild, DependsOn: []string{"b"}}
	if got := blockedBy(deeper, stopped, func(string) bool { return false }); got != "a" {
		t.Fatalf("blockedBy = %q, want the root cause rather than the nearest edge", got)
	}
}

// An adopted or fetched artifact opens none of its inputs, so a dependency that
// could not be produced does not stop it.
func TestBlockedByIgnoresAnArtifactThatIsNotBuilt(t *testing.T) {
	stopped := map[string]string{"a": "a"}
	for _, action := range []Action{ActionAdopt, ActionFetch} {
		step := Step{Artifact: "b", Action: action, DependsOn: []string{"a"}}
		if got := blockedBy(step, stopped, func(string) bool { return false }); got != "" {
			t.Errorf("blockedBy(%s) = %q, want no blockage", action, got)
		}
	}
}

// The transient root is created once and removed whole, so an input two
// dependents need is produced in one place and nothing survives the restore.
func TestTransientRootIsCreatedOnceAndRemoved(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	inputs := &transientRoot{}

	first, err := inputs.dir()
	if err != nil {
		t.Fatal(err)
	}
	second, err := inputs.dir()
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("dir() = %q then %q, want one directory for the whole restore", first, second)
	}
	if _, err := os.Stat(first); err != nil {
		t.Fatalf("the transient root was not created: %v", err)
	}

	inputs.remove()
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Fatalf("the transient root survived the restore: %v", err)
	}
}

// remove is safe on a root nothing ever needed, which is the common case: most
// restores adopt everything and never produce a build input.
func TestTransientRootRemoveWithoutUse(t *testing.T) {
	(&transientRoot{}).remove()
}

// A dependency that cannot be acquired stops its dependent, and the dependent is
// reported blocked rather than failed: one cause, named once.
func TestRunBlocksADependentRatherThanFailingIt(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, "echo star\n")
	index := newArtifact(t, "grch38/star-index", "echo index\n", edge(app))
	indexPath := vendor(t, root, index, "echo index\n")

	l := lock.New()
	l.Pins["grch38/star-index"] = pinOf(indexPath)
	// The dependency is a fetch this build cannot perform, which is the one
	// acquisition failure reachable without running a real build.
	digest := "sha256:" + strings.Repeat("a", 64)
	// A loopback host so resolution fails locally: this asserts what a fetch does
	// when no location serves the artifact, not what any real registry answers.
	if err := l.AddRemote(appPath, lock.Remote{Repository: "127.0.0.1:1/x/star", ManifestDigest: digest}); err != nil {
		t.Fatal(err)
	}

	report, err := Run(context.Background(), root, l, Options{lookup: nothingInstalled})
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("err = %v, want ErrIncomplete", err)
	}
	if len(report.Failures) != 1 || report.Failures[0].Name != "star/2.7.11b" {
		t.Fatalf("failures = %#v, want only the dependency", report.Failures)
	}
	if len(report.Blocked) != 1 {
		t.Fatalf("blocked = %#v, want the dependent", report.Blocked)
	}
	if got := report.Blocked[0]; got.Name != "grch38/star-index" || got.Cause != appPath {
		t.Errorf("blocked = %#v, want grch38/star-index blocked by %s", got, appPath)
	}
	if report.Complete() {
		t.Error("a report with a blocked artifact reports itself complete")
	}
}

// explicit.txt reproduces the identity and is always tried first. Its URLs rot,
// so under the default mode environment.yml is a second chance — it is the
// equivalence preimage, so a result matching it satisfies the mode.
func TestCondaSourcesTierByMatchMode(t *testing.T) {
	condaEntry := func(files ...string) *lock.Entry {
		return &lock.Entry{Manifest: meta.Manifest{Name: "cutadapt/5.0", BuildType: "conda"}}
	}
	both := map[string][]byte{
		conda.ExplicitFileName:    []byte("@EXPLICIT\n"),
		conda.EnvironmentFileName: []byte("dependencies: []\n"),
	}
	explicitOnly := map[string][]byte{conda.ExplicitFileName: []byte("@EXPLICIT\n")}

	for _, tc := range []struct {
		name    string
		sources map[string][]byte
		match   Match
		want    []string
	}{
		{"EquivalentTriesBoth", both, MatchEquivalence,
			[]string{conda.ExplicitFileName, conda.EnvironmentFileName}},
		{"IdentityReplaysExplicitOnly", both, MatchIdentity,
			[]string{conda.ExplicitFileName}},
		{"NothingToFallBackOn", explicitOnly, MatchEquivalence,
			[]string{conda.ExplicitFileName}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := condaSources(condaEntry(), tc.sources, tc.match)
			if len(got) != len(tc.want) {
				t.Fatalf("sources = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("sources = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

// A script or definition rebuild has one source and no tiering: its recipe is
// vendored verbatim and reproduces the identity outright.
func TestCondaSourcesLeaveOtherBuildTypesAlone(t *testing.T) {
	entry := &lock.Entry{Manifest: meta.Manifest{Name: "star/2.7.11b", BuildType: "script"}}
	got := condaSources(entry, map[string][]byte{conda.EnvironmentFileName: nil}, MatchEquivalence)
	if len(got) != 1 || got[0] != "" {
		t.Fatalf("sources = %v, want one unnamed source", got)
	}
}

// The transient tree is what someone reads when a build fails, so each staging
// directory is named for the artifact in it rather than randomly.
func TestTransientStagingIsNamedForTheArtifact(t *testing.T) {
	root := projectRoot(t)
	dep := newArtifact(t, "samtools/1.21", "echo samtools\n")
	depPath := vendor(t, root, dep, "echo samtools\n")

	entry, problems := func() (*lock.Entry, []lock.Problem) {
		l := lock.New()
		l.Pins["samtools/1.21"] = pinOf(depPath)
		verified, problems := lock.Verify(root, l)
		return verified.Entries[depPath], problems
	}()
	if len(problems) > 0 {
		t.Fatalf("problems = %v", problems)
	}

	want := capsule.EntryName(entry.Manifest.Name, entry.Identity.Digest())
	if !strings.Contains(want, "samtools--1.21@") {
		t.Fatalf("entry name = %q, want the encoded name and a short digest", want)
	}
}

// A lock that recorded no payload key has nothing to compare a rebuild with, so
// it says nothing rather than reading the artifact.
func TestPayloadDriftNeedsARecordedKey(t *testing.T) {
	if payloadDrifted(&lock.Entry{}, filepath.Join(t.TempDir(), "absent.sqf")) {
		t.Error("drift reported for a lock with no payload key")
	}
}

func TestPlaceAtRefusesADestinationInUse(t *testing.T) {
	dir := t.TempDir()
	output, destination := filepath.Join(dir, "built.sqf"), filepath.Join(dir, "tool.sqf")
	for path, data := range map[string]string{output: "new", destination: "old"} {
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reader, err := image.AcquireLock(destination, false)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close() //nolint:errcheck

	if _, err := placeAt(context.Background(), destination, output); !errors.Is(err, image.ErrInUse) {
		t.Errorf("err = %v, want ErrInUse", err)
	}
	if data, _ := os.ReadFile(destination); string(data) != "old" {
		t.Errorf("a file in use now holds %q", data)
	}
}

// A build over an artifact pinned only by path opens the file there, whichever of its paths is ready.
func TestRunBuildsOverAPathOnlyDependency(t *testing.T) {
	root, l, tool, _, at := bothWays(t)
	l.Pins[lock.PathPrefix+"a/tool.sqf"] = l.Pins["tool/1.0"]
	delete(l.Pins, "tool/1.0")
	occupied := filepath.Join(root, "a", "tool.sqf")
	if err := os.MkdirAll(filepath.Dir(occupied), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(occupied, []byte("something else"), 0o644); err != nil {
		t.Fatal(err)
	}
	report, err := Run(context.Background(), root, l, Options{lookup: nothingInstalled, lookupAt: presentAt(at, tool)})
	if !errors.Is(err, ErrIncomplete) || len(report.Blocked) != 0 || len(report.Failures) != 1 {
		t.Fatalf("err = %v, failures = %#v, blocked = %#v", err, report.Failures, report.Blocked)
	}
	// Nothing real is at the path, so the build that opens it fails there.
	if got := report.Failures[0]; got.Name != "index/1.0" || strings.Contains(got.Reason, "was not restored") {
		t.Errorf("failure = %#v", got)
	}
}

// A copy is the file its name pin has, beside which nothing is left, and a source that is gone fails the copy alone.
func TestRunCopiesTheNamedArtifactToItsPath(t *testing.T) {
	root, l, _, _, at := bothWays(t)
	source := filepath.Join(t.TempDir(), "tool.sqf")
	if err := os.WriteFile(source, []byte("the named build"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := Options{lookupAt: missingAt, lookup: func(name string, keys meta.Keys, _ Match, _ []string) (store.Candidate, bool) {
		return store.Candidate{Name: name, Path: source, Identity: keys.Identity, Equiv: keys.Equiv}, true
	}}
	report, err := Run(context.Background(), root, l, opts)
	if err != nil {
		t.Fatal(err)
	}
	var copied []Result
	for _, result := range report.Results {
		if result.Outcome == OutcomeCopied {
			copied = append(copied, result)
		}
	}
	if len(copied) != 1 || copied[0].Path != at || copied[0].Destination != "overlays/tool.sqf" {
		t.Errorf("copied = %#v", copied)
	}
	if data, _ := os.ReadFile(at); string(data) != "the named build" {
		t.Errorf("the path holds %q", data)
	}
	if left, _ := os.ReadDir(filepath.Dir(at)); len(left) != 1 {
		t.Errorf("left beside the copy: %v", left)
	}

	for _, path := range []string{source, at} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	report, err = Run(context.Background(), root, l, opts)
	if !errors.Is(err, ErrIncomplete) || len(report.Failures) != 1 || report.Failures[0].Destination != "overlays/tool.sqf" || len(report.Blocked) != 0 {
		t.Errorf("err = %v, failures = %#v, blocked = %#v", err, report.Failures, report.Blocked)
	}
}
