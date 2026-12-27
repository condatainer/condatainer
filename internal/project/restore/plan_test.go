package restore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/capsule"
	"github.com/condatainer/condatainer/internal/artifact/key"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/lifecycle"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/store"
)

func projectRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, lock.DirName), 0o775); err != nil {
		t.Fatal(err)
	}
	return root
}

// newArtifact builds a manifest whose keys its recipe really derives, so the plan
// runs over a closure that verifies rather than a stub.
func newArtifact(t *testing.T, name, recipe string, deps ...meta.Dependency) meta.Manifest {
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
	derived, err := key.Generate(manifest, key.Sources{meta.RecipeFileName: []byte(recipe)})
	if err != nil {
		t.Fatalf("generate keys for %s: %v", name, err)
	}
	manifest.Keys = derived.Keys()
	return manifest
}

func vendor(t *testing.T, root string, manifest meta.Manifest, recipe string) string {
	t.Helper()
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	relative, err := lock.StageEntry(root, capsule.EntryName(manifest.Name, manifest.Keys.Identity.Digest()),
		map[string][]byte{meta.FileName: data, meta.RecipeFileName: []byte(recipe)})
	if err != nil {
		t.Fatal(err)
	}
	return relative
}

// A frozen environment records one key under payload-tree-v1 and vendors no
// source: it was captured, not built.
func frozenEnv(t *testing.T, root string) string {
	t.Helper()
	ref := meta.KeyRef{Scheme: string(key.PayloadTreeV1), SHA256: strings.Repeat("c", 64)}
	manifest := meta.Manifest{
		SchemaVersion: meta.SchemaVersion,
		Name:          meta.EnvName,
		Type:          artifact.TypeEnv,
		BuildType:     meta.BuildTypeSnapshot,
		Platform:      meta.Platform{OS: "linux", Arch: meta.NativeArch()},
		Keys:          meta.Keys{Identity: ref, Equiv: ref},
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	relative, err := lock.StageEntry(root, capsule.EntryName(manifest.Name, ref.Digest()),
		map[string][]byte{meta.FileName: data})
	if err != nil {
		t.Fatal(err)
	}
	return relative
}

// A frozen environment is refused while planning rather than planned as a
// rebuild: nothing it could be rebuilt from exists, so a registry copy is the
// only thing that produces it.
func TestComputeRefusesToRebuildAFrozenEnvironment(t *testing.T) {
	root := projectRoot(t)
	artifact := frozenEnv(t, root)

	l := lock.New()
	l.Pins[lock.PathPrefix+"overlays/env.sqf"] = pinOf(artifact)

	plan := Compute(root, l, Options{lookup: nothingInstalled})
	if plan.Complete() {
		t.Fatal("a rebuild was planned for an artifact with no sources")
	}
	if len(plan.Steps) != 1 || plan.Steps[0].Action != ActionUnavailable {
		t.Fatalf("steps = %#v, want one unavailable step", plan.Steps)
	}
	if !strings.Contains(strings.Join(plan.AllProblems(), " "), "records no registry that holds it") {
		t.Errorf("the refusal does not say why: %v", plan.AllProblems())
	}

	// A recorded remote is the one thing that makes it obtainable — including
	// under --no-prebuilt, which chooses building over fetching and so has
	// nothing to say about something that cannot be built.
	l.Remotes = map[string][]lock.Remote{artifact: {{Repository: "ghcr.io/x/y", ManifestDigest: "sha256:" + strings.Repeat("d", 64)}}}
	for _, skip := range []bool{false, true} {
		plan := Compute(root, l, Options{lookup: nothingInstalled, SkipPrebuilt: skip})
		if !plan.Complete() || plan.Steps[0].Action != ActionFetch {
			t.Fatalf("SkipPrebuilt=%v: steps = %#v, problems = %v", skip, plan.Steps, plan.Problems)
		}
	}
}

func edge(manifest meta.Manifest) meta.Dependency {
	return meta.Dependency{Name: manifest.Name, Type: manifest.Type,
		Identity: manifest.Keys.Identity, Equiv: manifest.Keys.Equiv, Role: meta.RoleApp}
}

// nothingInstalled is a host with no images at all.
func nothingInstalled(string, meta.Keys, Match, []string) (store.Candidate, bool) {
	return store.Candidate{}, false
}

// installed reports an exact hit for the named artifacts.
func installed(names ...string) lookupFunc {
	have := make(map[string]bool, len(names))
	for _, name := range names {
		have[name] = true
	}
	return func(name string, keys meta.Keys, _ Match, _ []string) (store.Candidate, bool) {
		if !have[name] {
			return store.Candidate{}, false
		}
		return store.Candidate{Name: name, Path: "/images/" + name + ".sqf",
			Layout: store.LayoutFlat, Identity: keys.Identity, Equiv: keys.Equiv}, true
	}
}

// substitute reports a hit for the named artifact at a different identity but
// the locked equivalence — what a Conda re-solve onto the same versions looks
// like. Under MatchIdentity it is not a hit at all.
func substitute(name string) lookupFunc {
	return func(got string, keys meta.Keys, match Match, _ []string) (store.Candidate, bool) {
		if got != name || match.Normalize() == MatchIdentity {
			return store.Candidate{}, false
		}
		other := meta.KeyRef{Scheme: keys.Identity.Scheme, SHA256: strings.Repeat("e", 64)}
		return store.Candidate{Name: got, Path: "/images/" + got + ".sqf",
			Layout: store.LayoutFlat, Identity: other, Equiv: keys.Equiv}, true
	}
}

func steps(plan *Plan) map[string]Step {
	out := make(map[string]Step, len(plan.Steps))
	for _, step := range plan.Steps {
		out[step.Name] = step
	}
	return out
}

func TestComputeAdoptsWhatIsAlreadyPresent(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, "echo star\n")

	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)

	plan := Compute(root, l, Options{lookup: installed("star/2.7.11b")})
	if !plan.Complete() {
		t.Fatalf("problems: %v", plan.Problems)
	}
	if plan.Work() != 0 {
		t.Errorf("a satisfied project reported %d step(s) of work", plan.Work())
	}
	step := steps(plan)["star/2.7.11b"]
	if step.Action != ActionAdopt || step.Path == "" || !step.Direct {
		t.Fatalf("step = %#v", step)
	}
	if len(step.Requests) != 1 || step.Requests[0] != "star/2.7.11b" {
		t.Errorf("requests = %v", step.Requests)
	}
}

// A recipe this client cannot read stops a rebuild and nothing else: the lock verifies, and a copy is still adopted or fetched.
func TestComputeSkipsARebuildItCannotRead(t *testing.T) {
	old := lifecycle.Client
	lifecycle.Client = "1.0.0"
	t.Cleanup(func() { lifecycle.Client = old })

	for recipe, want := range map[string]string{
		"#MIN_VERSION: 99.0\necho star\n": "needs CNT 99.0 to rebuild",
		"#NOPE: x\necho star\n":           "vendored recipe:1: #NOPE: is not a build recipe header in CondaTainer 1.0.0",
	} {
		root := projectRoot(t)
		app := newArtifact(t, "star/2.7.11b", recipe)
		appPath := vendor(t, root, app, recipe)
		l := lock.New()
		l.Pins["star/2.7.11b"] = pinOf(appPath)

		plan := Compute(root, l, Options{lookup: nothingInstalled})
		if step := steps(plan)["star/2.7.11b"]; !plan.Runnable() || !slices.Equal(step.Problems, []string{want}) {
			t.Errorf("problems = %v, %v; want %q on the step", plan.Problems, step.Problems, want)
		}
		if plan := Compute(root, l, Options{lookup: installed("star/2.7.11b")}); !plan.Complete() {
			t.Errorf("an installed copy needs no recipe: %v", plan.AllProblems())
		}
	}
}

// A recorded prebuilt is preferred to a build, and --no-prebuilt suppresses it.
func TestComputeChoosesFetchOrBuild(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, "echo star\n")

	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)
	digest := "sha256:" + strings.Repeat("a", 64)
	if err := l.AddRemote(appPath, lock.Remote{Repository: "ghcr.io/x/star", ManifestDigest: digest}); err != nil {
		t.Fatal(err)
	}

	online := Compute(root, l, Options{lookup: nothingInstalled})
	if got := steps(online)["star/2.7.11b"].Action; got != ActionFetch {
		t.Errorf("action = %q, want fetch", got)
	}
	fromSource := Compute(root, l, Options{SkipPrebuilt: true, lookup: nothingInstalled})
	if got := steps(fromSource)["star/2.7.11b"].Action; got != ActionBuild {
		t.Errorf("--no-prebuilt action = %q, want build", got)
	}
	if !online.Complete() || !fromSource.Complete() {
		t.Errorf("problems: %v %v", online.Problems, fromSource.Problems)
	}
}

// Without an remote there is nowhere to fetch from, so a miss is a rebuild.
func TestComputeBuildsWhenNoOriginIsRecorded(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, "echo star\n")

	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)

	if got := steps(Compute(root, l, Options{lookup: nothingInstalled}))["star/2.7.11b"].Action; got != ActionBuild {
		t.Fatalf("action = %q, want build", got)
	}
}

// Dependencies come first, and a closure-only node is planned but not direct.
func TestComputeOrdersDependenciesFirst(t *testing.T) {
	root := projectRoot(t)
	dep := newArtifact(t, "zlib/1.3", "echo zlib\n")
	depPath := vendor(t, root, dep, "echo zlib\n")
	data := newArtifact(t, "index/1.0", "echo index\n", edge(dep))
	dataPath := vendor(t, root, data, "echo index\n")

	l := lock.New()
	l.Pins["index/1.0"] = pinOf(dataPath)

	plan := Compute(root, l, Options{lookup: nothingInstalled})
	if !plan.Complete() {
		t.Fatalf("problems: %v", plan.Problems)
	}
	if len(plan.Steps) != 2 {
		t.Fatalf("steps = %#v, want the closure planned", plan.Steps)
	}
	if plan.Steps[0].Name != "zlib/1.3" || plan.Steps[1].Name != "index/1.0" {
		t.Fatalf("order = %s then %s, want the dependency first", plan.Steps[0].Name, plan.Steps[1].Name)
	}
	if plan.Steps[0].Direct {
		t.Error("a closure-only node was reported as direct")
	}
	if got := plan.Steps[1].DependsOn; len(got) != 1 || got[0] != depPath {
		t.Errorf("depends_on = %v, want %q", got, depPath)
	}
}

// A present dependency is adopted even when its dependent must be rebuilt.
func TestComputeMixesAdoptionAndRebuild(t *testing.T) {
	root := projectRoot(t)
	dep := newArtifact(t, "zlib/1.3", "echo zlib\n")
	vendor(t, root, dep, "echo zlib\n")
	data := newArtifact(t, "index/1.0", "echo index\n", edge(dep))
	dataPath := vendor(t, root, data, "echo index\n")

	l := lock.New()
	l.Pins["index/1.0"] = pinOf(dataPath)

	plan := Compute(root, l, Options{lookup: installed("zlib/1.3")})
	byName := steps(plan)
	if byName["zlib/1.3"].Action != ActionAdopt {
		t.Errorf("dependency action = %q, want adopt", byName["zlib/1.3"].Action)
	}
	if byName["index/1.0"].Action != ActionBuild {
		t.Errorf("root action = %q, want build", byName["index/1.0"].Action)
	}
	if plan.Work() != 1 {
		t.Errorf("work = %d, want only the rebuild", plan.Work())
	}
}

// archArtifact is artifact built for one architecture. The recipe differs per
// architecture, as a real build's identity does.
func archArtifact(t *testing.T, name, arch string, deps ...meta.Dependency) (meta.Manifest, string) {
	t.Helper()
	recipe := "echo " + name + " " + arch + "\n"
	manifest := newArtifact(t, name, recipe, deps...)
	manifest.Platform.Arch = arch
	derived, err := key.Generate(manifest, key.Sources{meta.RecipeFileName: []byte(recipe)})
	if err != nil {
		t.Fatal(err)
	}
	manifest.Keys = derived.Keys()
	return manifest, recipe
}

func archPin(artifacts map[string]string) lock.PinEntry {
	return lock.PinEntry{Artifacts: artifacts}
}

// Each architecture's artifact is planned on its own machine and the other's is not reached.
func TestComputePlansOnlyThisMachinesArtifact(t *testing.T) {
	root := projectRoot(t)
	amd, amdRecipe := archArtifact(t, "star/2.7.11b", "amd64")
	arm, armRecipe := archArtifact(t, "star/2.7.11b", "arm64")
	amdPath, armPath := vendor(t, root, amd, amdRecipe), vendor(t, root, arm, armRecipe)

	l := lock.New()
	l.Archs = []string{"amd64", "arm64"}
	l.Pins["star/2.7.11b"] = archPin(map[string]string{"amd64": amdPath, "arm64": armPath})

	for host, want := range map[string]string{"amd64": amdPath, "arm64": armPath} {
		plan := Compute(root, l, Options{HostArch: host, lookup: nothingInstalled})
		if !plan.Complete() || len(plan.Steps) != 1 || plan.Steps[0].Artifact != want {
			t.Errorf("%s: steps = %#v, problems = %v, want only %s", host, plan.Steps, plan.Problems, want)
		}
	}
}

// A pin with no artifact for the host is named, and a lock that does not cover
// the host is one message for the whole lock.
func TestComputeRefusesAHostWithNoArtifact(t *testing.T) {
	root := projectRoot(t)
	amd, recipe := archArtifact(t, "star/2.7.11b", "amd64")
	amdPath := vendor(t, root, amd, recipe)

	l := lock.New()
	l.Pins["star/2.7.11b"] = archPin(map[string]string{"amd64": amdPath})
	sam, samRecipe := archArtifact(t, "samtools/1.21", "amd64")
	l.Pins["samtools/1.21"] = archPin(map[string]string{"amd64": vendor(t, root, sam, samRecipe)})

	l.Archs = []string{"amd64"}
	plan := Compute(root, l, Options{HostArch: "arm64", lookup: nothingInstalled})
	if got := strings.Join(plan.Problems, "\n"); len(plan.Problems) != 1 || !strings.Contains(got, "does not cover arm64") {
		t.Errorf("uncovered host: problems = %v, want the lock named as not covering arm64", plan.Problems)
	}

	l.Archs = []string{"amd64", "arm64"}
	plan = Compute(root, l, Options{HostArch: "arm64", lookup: nothingInstalled})
	if got := strings.Join(plan.Problems, "\n"); !strings.Contains(got, "star/2.7.11b: has no arm64 artifact") {
		t.Errorf("covered host: problems = %v, want the pin named", plan.Problems)
	}
}

// A noarch pin serves every host, with its own key.
func TestComputeTakesANoarchPinOnAnyHost(t *testing.T) {
	root := projectRoot(t)
	data, recipe := archArtifact(t, "refdata/1.0", meta.ArchNone)
	dataPath := vendor(t, root, data, recipe)

	l := lock.New()
	l.Archs = []string{"amd64", "arm64"}
	l.Pins["refdata/1.0"] = archPin(map[string]string{meta.ArchNone: dataPath})

	for _, host := range []string{"amd64", "arm64"} {
		if plan := Compute(root, l, Options{HostArch: host, lookup: nothingInstalled}); !plan.Complete() {
			t.Errorf("%s: noarch was rejected: %v", host, plan.Problems)
		}
	}
}

// A noarch artifact built over an architecture-bound tool is rebuilt only where
// that tool runs. Elsewhere it comes from its registry copy, and --no-prebuilt
// cannot be honoured.
func TestComputeRefusesToRebuildOverAForeignTool(t *testing.T) {
	root := projectRoot(t)
	tool, toolRecipe := archArtifact(t, "samtools/1.21", "amd64")
	vendor(t, root, tool, toolRecipe)
	data, recipe := archArtifact(t, "faidx/1.0", meta.ArchNone, edge(tool))
	dataPath := vendor(t, root, data, recipe)

	l := lock.New()
	l.Archs = []string{"amd64", "arm64"}
	l.Pins["faidx/1.0"] = archPin(map[string]string{meta.ArchNone: dataPath})

	plan := Compute(root, l, Options{HostArch: "arm64", lookup: nothingInstalled})
	if got := strings.Join(plan.AllProblems(), "\n"); plan.Complete() || !strings.Contains(got, "faidx/1.0: cannot be rebuilt on arm64") {
		t.Fatalf("problems = %v, want the pin named", plan.AllProblems())
	}
	if plan := Compute(root, l, Options{HostArch: "amd64", lookup: nothingInstalled}); !plan.Complete() {
		t.Errorf("amd64 runs the tool, yet: %v", plan.Problems)
	}

	l.Remotes = map[string][]lock.Remote{dataPath: {{Repository: "ghcr.io/x/y", ManifestDigest: "sha256:" + strings.Repeat("d", 64)}}}
	plan = Compute(root, l, Options{HostArch: "arm64", lookup: nothingInstalled})
	if !plan.Complete() || plan.Steps[0].Action != ActionFetch {
		t.Errorf("the registry copy was not used: steps = %#v, problems = %v", plan.Steps, plan.Problems)
	}
	plan = Compute(root, l, Options{HostArch: "arm64", lookup: nothingInstalled, SkipPrebuilt: true})
	if plan.Complete() {
		t.Error("--no-prebuilt was honoured across architectures")
	}
}

// A rebuild that would prompt cannot run unattended, and planning says so
// before anything starts.
func TestComputeReportsInteractiveRebuilds(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "star/2.7.11b", "echo star\n")
	app.Source.RequiresInput = true
	derived, err := key.Generate(app, key.Sources{meta.RecipeFileName: []byte("echo star\n")})
	if err != nil {
		t.Fatal(err)
	}
	app.Keys = derived.Keys()
	appPath := vendor(t, root, app, "echo star\n")

	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)

	if plan := Compute(root, l, Options{lookup: nothingInstalled}); plan.Complete() {
		t.Fatal("an interactive rebuild was planned without comment")
	}
	// Adopting it needs no rebuild, so the prompt never arises.
	if plan := Compute(root, l, Options{lookup: installed("star/2.7.11b")}); !plan.Complete() {
		t.Fatalf("an adopted artifact was blocked on its prompt: %v", plan.Problems)
	}
}

// An unsound lock stops planning: acquiring against an inconsistent
// specification would only fail later, further from the cause.
func TestComputeStopsOnAnInvalidLock(t *testing.T) {
	root := projectRoot(t)
	l := lock.New()
	l.Pins["ghost/1.0"] = pinOf(lock.EntryPath("ghost--1.0@aaaaaaaaaaaa"))

	plan := Compute(root, l, Options{lookup: nothingInstalled})
	if plan.Complete() || len(plan.Steps) != 0 {
		t.Fatalf("plan = %#v", plan)
	}
}

// A diamond is planned once, with both parents depending on it.
func TestComputePlansADiamondOnce(t *testing.T) {
	root := projectRoot(t)
	shared := newArtifact(t, "zlib/1.3", "echo zlib\n")
	sharedPath := vendor(t, root, shared, "echo zlib\n")
	left := newArtifact(t, "index/1.0", "echo index\n", edge(shared))
	leftPath := vendor(t, root, left, "echo index\n")
	right := newArtifact(t, "other/1.0", "echo other\n", edge(shared))
	rightPath := vendor(t, root, right, "echo other\n")

	l := lock.New()
	l.Pins["index/1.0"] = pinOf(leftPath)
	l.Pins["other/1.0"] = pinOf(rightPath)

	plan := Compute(root, l, Options{lookup: nothingInstalled})
	if !plan.Complete() {
		t.Fatalf("problems: %v", plan.Problems)
	}
	if len(plan.Steps) != 3 {
		t.Fatalf("steps = %d, want the shared node planned once", len(plan.Steps))
	}
	if plan.Steps[0].Artifact != sharedPath {
		t.Errorf("order = %v, want the shared dependency first", plan.Steps[0].Artifact)
	}
}

// A name key must equal the artifact's own name, so two name keys can never
// select one artifact. Each direct step answers exactly one request.
func TestComputeGivesEachDirectStepOneRequest(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, "echo star\n")
	other := newArtifact(t, "cutadapt/5.0", "echo cutadapt\n")
	otherPath := vendor(t, root, other, "echo cutadapt\n")

	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)
	l.Pins["cutadapt/5.0"] = pinOf(otherPath)

	plan := Compute(root, l, Options{lookup: installed("star/2.7.11b", "cutadapt/5.0")})
	if !plan.Complete() {
		t.Fatalf("problems: %v", plan.Problems)
	}
	if len(plan.Steps) != 2 {
		t.Fatalf("steps = %d, want one per artifact", len(plan.Steps))
	}
	for _, step := range plan.Steps {
		if len(step.Requests) != 1 {
			t.Errorf("%s answers %v, want exactly one request", step.Name, step.Requests)
		}
	}
}

// Equivalence is the default: an artifact that can substitute for the locked one
// is adopted, and the plan says which identity it actually got.
func TestComputeAdoptsAnEquivalentSubstituteByDefault(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, "echo star\n")

	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)

	plan := Compute(root, l, Options{lookup: substitute("star/2.7.11b")})
	if !plan.Complete() {
		t.Fatalf("problems: %v", plan.Problems)
	}
	if plan.Match != MatchEquivalence {
		t.Errorf("match = %q, want equivalent by default", plan.Match)
	}
	step := plan.Steps[0]
	if step.Action != ActionAdopt {
		t.Fatalf("action = %q, want adopt", step.Action)
	}
	if step.Identity != app.Keys.Identity {
		t.Errorf("identity = %v, want the locked one", step.Identity)
	}
	if step.Found.Empty() || step.Found == step.Identity {
		t.Errorf("found = %v, want the substitute's own identity", step.Found)
	}
	if plan.Work() != 0 {
		t.Errorf("work = %d, want none: an equivalent copy is already here", plan.Work())
	}
}

// MatchIdentity refuses the substitute and plans to produce the exact build.
func TestComputeRefusesASubstituteUnderMatchIdentity(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, "echo star\n")

	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)

	plan := Compute(root, l, Options{Match: MatchIdentity, lookup: substitute("star/2.7.11b")})
	if !plan.Complete() {
		t.Fatalf("problems: %v", plan.Problems)
	}
	if plan.Match != MatchIdentity {
		t.Errorf("match = %q", plan.Match)
	}
	step := plan.Steps[0]
	if step.Action != ActionBuild {
		t.Fatalf("action = %q, want build: the exact identity is absent", step.Action)
	}
	if !step.Found.Empty() {
		t.Errorf("found = %v, want empty: nothing was adopted", step.Found)
	}
}

// An exact hit is never reported as a substitution, in either mode.
func TestComputeLeavesFoundEmptyForAnExactHit(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, "echo star\n")

	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(appPath)

	for _, match := range []Match{MatchEquivalence, MatchIdentity} {
		plan := Compute(root, l, Options{Match: match, lookup: installed("star/2.7.11b")})
		step := plan.Steps[0]
		if step.Action != ActionAdopt || !step.Found.Empty() {
			t.Errorf("%s: step = %#v, want a plain adoption", match, step)
		}
	}
}

// A `path:` pin is a project output, not something to find in the store.
// Resolving it against the images roots would report success while the declared
// path stays empty and the script still fails at mount time.
func TestComputePlansAPathSelectionAtItsProjectDestination(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "tool/1.0", "echo tool\n")
	appPath := vendor(t, root, app, "echo tool\n")

	l := lock.New()
	l.Pins[lock.PathPrefix+"overlays/tool.sqf"] = pinOf(appPath)

	// installed() would answer for this artifact if the store were consulted.
	plan := Compute(root, l, Options{lookup: installed("tool/1.0")})
	if !plan.Complete() {
		t.Fatalf("problems: %v", plan.Problems)
	}
	step := plan.Steps[0]
	if step.Destination != "overlays/tool.sqf" {
		t.Fatalf("destination = %q, want the declared project path", step.Destination)
	}
	if step.Action != ActionBuild {
		t.Errorf("action = %q, want build: nothing is at the project path, and a store copy is not a substitute", step.Action)
	}
	if step.Layout != "" {
		t.Errorf("layout = %q, want none: a project path is not a store namespace", step.Layout)
	}
}

// A project path already holding the right artifact is adopted in place.
func TestComputeAdoptsAnExistingProjectPath(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "tool/1.0", "echo tool\n")
	appPath := vendor(t, root, app, "echo tool\n")

	l := lock.New()
	l.Pins[lock.PathPrefix+"overlays/tool.sqf"] = pinOf(appPath)

	at := filepath.Join(root, "overlays", "tool.sqf")
	plan := Compute(root, l, Options{lookup: nothingInstalled, lookupAt: presentAt(at, app)})
	if !plan.Complete() {
		t.Fatalf("problems: %v", plan.Problems)
	}
	step := plan.Steps[0]
	if step.Action != ActionAdopt || step.Path != at {
		t.Fatalf("step = %#v, want adoption at %s", step, at)
	}
	if plan.Work() != 0 {
		t.Errorf("work = %d, want none", plan.Work())
	}
}

// A project path is the only place a restore can destroy a file, so one holding
// something the lock does not name is refused before anything is acquired.
func TestComputeRefusesToOverwriteAProjectPath(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "tool/1.0", "echo tool\n")
	appPath := vendor(t, root, app, "echo tool\n")

	l := lock.New()
	l.Pins[lock.PathPrefix+"overlays/tool.sqf"] = pinOf(appPath)

	at := filepath.Join(root, "overlays", "tool.sqf")
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte("copied from somewhere else"), 0o644); err != nil {
		t.Fatal(err)
	}

	plan := Compute(root, l, Options{lookup: nothingInstalled, lookupAt: missingAt})
	if plan.Complete() {
		t.Fatal("the file at the project path would have been overwritten without a word")
	}
	if step := plan.Steps[0]; step.Replaces == "" {
		t.Error("replaces is empty, so a dry run cannot say what is about to be lost")
	}

	// --replace is the deliberate act, and it plans the overwrite.
	forced := Compute(root, l, Options{lookup: nothingInstalled, lookupAt: missingAt, Replace: true})
	if !forced.Complete() {
		t.Fatalf("problems with --replace: %v", forced.Problems)
	}
	if step := forced.Steps[0]; step.Action != ActionBuild || step.Replaces == "" {
		t.Fatalf("step = %#v, want a build that reports what it replaces", step)
	}
}

// A symlink or a folder at a project path is never replaced, so the plan says so before anything is built.
func TestComputeSkipsAProjectPathThatIsNotAFile(t *testing.T) {
	for want, place := range map[string]func(at string) error{
		"a broken symlink is there; remove it first": func(at string) error { return os.Symlink("elsewhere.sqf", at) },
		"a folder is there; remove it first":         func(at string) error { return os.Mkdir(at, 0o755) },
	} {
		root := projectRoot(t)
		app := newArtifact(t, "tool/1.0", "echo tool\n")
		l := lock.New()
		l.Pins[lock.PathPrefix+"tool.sqf"] = pinOf(vendor(t, root, app, "echo tool\n"))
		if err := place(filepath.Join(root, "tool.sqf")); err != nil {
			t.Fatal(err)
		}
		plan := Compute(root, l, Options{lookup: nothingInstalled, Replace: true})
		if got := plan.Steps[0].Problems; len(got) != 1 || got[0] != want {
			t.Errorf("problems = %q, want %q", got, want)
		}
	}
}

// A write-protected file is never replaced, so the plan says so before anything is built, and --replace is not offered.
func TestComputeSkipsAWriteProtectedProjectPath(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the write bit")
	}
	root := projectRoot(t)
	app := newArtifact(t, "tool/1.0", "echo tool\n")
	l := lock.New()
	l.Pins[lock.PathPrefix+"tool.sqf"] = pinOf(vendor(t, root, app, "echo tool\n"))
	if err := os.WriteFile(filepath.Join(root, "tool.sqf"), []byte("another"), 0o444); err != nil {
		t.Fatal(err)
	}
	for _, replace := range []bool{false, true} {
		plan := Compute(root, l, Options{lookup: nothingInstalled, Replace: replace})
		want := "a write-protected file is there"
		if got := plan.Steps[0].Problems; len(got) != 1 || got[0] != want {
			t.Errorf("replace %v: problems = %q, want %q", replace, got, want)
		}
	}
}

// Nothing is being replaced when the path already holds the locked artifact.
func TestComputeReportsNoReplacementWhenAdopting(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "tool/1.0", "echo tool\n")
	appPath := vendor(t, root, app, "echo tool\n")

	l := lock.New()
	l.Pins[lock.PathPrefix+"overlays/tool.sqf"] = pinOf(appPath)

	at := filepath.Join(root, "overlays", "tool.sqf")
	plan := Compute(root, l, Options{lookup: nothingInstalled, lookupAt: presentAt(at, app)})
	if step := plan.Steps[0]; step.Replaces != "" {
		t.Fatalf("replaces = %q, want none", step.Replaces)
	}
}

// Two paths pinning one artifact are two files to produce.
func TestComputePlansEachProjectDestinationSeparately(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "tool/1.0", "echo tool\n")
	appPath := vendor(t, root, app, "echo tool\n")

	l := lock.New()
	l.Pins[lock.PathPrefix+"a/tool.sqf"] = pinOf(appPath)
	l.Pins[lock.PathPrefix+"b/tool.sqf"] = pinOf(appPath)

	plan := Compute(root, l, Options{lookup: nothingInstalled})
	if len(plan.Steps) != 2 {
		t.Fatalf("steps = %d, want one per destination", len(plan.Steps))
	}
	if plan.Steps[0].Destination != "a/tool.sqf" || plan.Steps[1].Destination != "b/tool.sqf" {
		t.Fatalf("destinations = %q, %q", plan.Steps[0].Destination, plan.Steps[1].Destination)
	}
}

// bothWays is a project whose tool/1.0 is pinned by name and at overlays/tool.sqf, and index/1.0 builds over it.
func bothWays(t *testing.T) (root string, l *lock.Lock, tool meta.Manifest, toolPath, at string) {
	t.Helper()
	root = projectRoot(t)
	tool = newArtifact(t, "tool/1.0", "echo tool\n")
	toolPath = vendor(t, root, tool, "echo tool\n")
	index := newArtifact(t, "index/1.0", "echo index\n", edge(tool))
	l = lock.New()
	l.Pins["tool/1.0"] = pinOf(toolPath)
	l.Pins[lock.PathPrefix+"overlays/tool.sqf"] = pinOf(toolPath)
	l.Pins["index/1.0"] = pinOf(vendor(t, root, index, "echo index\n"))
	return root, l, tool, toolPath, filepath.Join(root, "overlays", "tool.sqf")
}

// An artifact pinned by name and by path is acquired by name, and a missing path is a copy of it.
func TestComputeCopiesTheNamedArtifactToItsPath(t *testing.T) {
	root, l, tool, toolPath, at := bothWays(t)
	for name, tc := range map[string]struct {
		opts        Options
		named, path Action
	}{
		"neither here":  {Options{lookup: nothingInstalled, lookupAt: missingAt}, ActionBuild, ActionCopy},
		"path missing":  {Options{lookup: installed("tool/1.0"), lookupAt: missingAt}, ActionAdopt, ActionCopy},
		"both here":     {Options{lookup: installed("tool/1.0"), lookupAt: presentAt(at, tool)}, ActionAdopt, ActionAdopt},
		"named missing": {Options{lookup: nothingInstalled, lookupAt: presentAt(at, tool)}, ActionBuild, ActionAdopt},
	} {
		plan := Compute(root, l, tc.opts)
		if !plan.Complete() {
			t.Errorf("%s: problems: %v", name, plan.AllProblems())
		}
		got := stepsFor(plan, toolPath)
		if len(got) != 2 || got[0].Destination != "" || got[1].Destination != "overlays/tool.sqf" {
			t.Errorf("%s: steps = %#v, want the name and then the path", name, got)
			continue
		}
		if got[0].Action != tc.named || got[1].Action != tc.path {
			t.Errorf("%s: actions = %s, %s, want %s, %s", name, got[0].Action, got[1].Action, tc.named, tc.path)
		}
	}
}

// A file in the way of a copy holds back the copy alone, and never the job that builds the artifact.
func TestComputeSkipsOnlyTheCopyOverADifferentFile(t *testing.T) {
	root, l, _, toolPath, at := bothWays(t)
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte("something else"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := Options{lookup: nothingInstalled, lookupAt: missingAt}
	for _, step := range Compute(root, l, opts).Steps {
		if step.Skipped() != (step.Action == ActionCopy) {
			t.Errorf("%s: problems = %v, cause = %q", step.Label(), step.Problems, step.Cause)
		}
	}

	opts.Only = toolPath
	if plan := Compute(root, l, opts); !plan.Complete() || len(plan.Steps) != 1 {
		t.Errorf("--only: steps = %#v", plan.Steps)
	}
}

// A copy has the named artifact as its cause when that is skipped.
func TestComputeSkipsTheCopyOfASkippedArtifact(t *testing.T) {
	root, l, _, toolPath, _ := bothWays(t)
	plan := Compute(root, l, Options{lookup: nothingInstalled, lookupAt: missingAt,
		busy: map[string]string{artifactKey(toolPath): "held"}})
	if got := stepsFor(plan, toolPath); len(got) != 2 || got[1].Cause != toolPath {
		t.Errorf("steps = %#v", got)
	}
}

// Restoring the path pin alone keeps the name it is copied from, and nothing else.
func TestComputeKeepsTheSourceOfAChosenCopy(t *testing.T) {
	root, l, _, toolPath, _ := bothWays(t)
	plan := Compute(root, l, Options{lookup: nothingInstalled, lookupAt: missingAt,
		Pins: []string{lock.PathPrefix + "overlays/tool.sqf"}})
	if len(plan.Steps) != 2 || len(stepsFor(plan, toolPath)) != 2 {
		t.Errorf("steps = %#v", plan.Steps)
	}
	plan = Compute(root, l, Options{lookup: nothingInstalled, lookupAt: missingAt, Pins: []string{"index/1.0"}})
	if len(plan.Steps) != 2 || len(stepsFor(plan, toolPath)) != 1 {
		t.Errorf("steps for the dependent = %#v", plan.Steps)
	}
}

// A closure dependency of a project-path root is an ordinary named artifact and
// still goes to the store — only the root itself is project-owned.
func TestComputeKeepsAPathRootsChildrenStoreBound(t *testing.T) {
	root := projectRoot(t)
	dep := newArtifact(t, "zlib/1.3", "echo zlib\n")
	depPath := vendor(t, root, dep, "echo zlib\n")
	data := newArtifact(t, "index/1.0", "echo index\n", edge(dep))
	dataPath := vendor(t, root, data, "echo index\n")

	l := lock.New()
	l.Pins[lock.PathPrefix+"overlays/index.sqf"] = pinOf(dataPath)

	plan := Compute(root, l, Options{lookup: nothingInstalled})
	if !plan.Complete() {
		t.Fatalf("problems: %v", plan.Problems)
	}
	if len(plan.Steps) != 2 {
		t.Fatalf("steps = %d, want the dependency and the root", len(plan.Steps))
	}
	child, rootStep := plan.Steps[0], plan.Steps[1]
	if child.Artifact != depPath || child.Destination != "" {
		t.Errorf("child = %#v, want a store-bound dependency", child)
	}
	if rootStep.Destination != "overlays/index.sqf" {
		t.Errorf("root destination = %q", rootStep.Destination)
	}
}

// missingAt reports nothing usable at the path, whatever bytes are actually
// there.
func missingAt(string, string, meta.Keys, Match) (store.Candidate, bool) {
	return store.Candidate{}, false
}

// presentAt reports the artifact as already sitting at one exact path.
func presentAt(path string, manifest meta.Manifest) lookupAtFunc {
	return func(got, name string, keys meta.Keys, _ Match) (store.Candidate, bool) {
		if got != path || name != manifest.Name {
			return store.Candidate{}, false
		}
		return store.Candidate{Name: name, Path: got,
			Identity: keys.Identity, Equiv: keys.Equiv}, true
	}
}

// A closure entry is a build input. When its dependent is adopted, nothing ever
// opens it, so acquiring it would be pure waste.
func TestComputeSkipsAClosureInputNothingNeeds(t *testing.T) {
	root := projectRoot(t)
	dep := newArtifact(t, "samtools/1.21", "echo old\n")
	vendor(t, root, dep, "echo old\n")
	data := newArtifact(t, "index/1.0", "echo index\n", edge(dep))
	dataPath := vendor(t, root, data, "echo index\n")

	l := lock.New()
	l.Pins["index/1.0"] = pinOf(dataPath)

	plan := Compute(root, l, Options{lookup: installed("index/1.0")})
	if !plan.Complete() {
		t.Fatalf("problems: %v", plan.Problems)
	}
	if len(plan.Steps) != 1 || plan.Steps[0].Name != "index/1.0" {
		t.Fatalf("steps = %#v, want only the adopted pin", plan.Steps)
	}
	if plan.Work() != 0 {
		t.Errorf("work = %d, want none", plan.Work())
	}
}

// The same input is planned once its dependent actually has to be built.
func TestComputeKeepsAClosureInputABuildNeeds(t *testing.T) {
	root := projectRoot(t)
	dep := newArtifact(t, "samtools/1.21", "echo old\n")
	depPath := vendor(t, root, dep, "echo old\n")
	data := newArtifact(t, "index/1.0", "echo index\n", edge(dep))
	dataPath := vendor(t, root, data, "echo index\n")

	l := lock.New()
	l.Pins["index/1.0"] = pinOf(dataPath)

	plan := Compute(root, l, Options{lookup: nothingInstalled})
	if len(plan.Steps) != 2 {
		t.Fatalf("steps = %#v, want the input and its dependent", plan.Steps)
	}
	if plan.Steps[0].Artifact != depPath || plan.Steps[0].Direct {
		t.Errorf("first step = %#v, want the closure-only input", plan.Steps[0])
	}
}

// A pruned step's problems are not the plan's: an input nothing needs cannot
// refuse a restore for being built for another architecture.
func TestComputeIgnoresProblemsFromAPrunedInput(t *testing.T) {
	root := projectRoot(t)
	dep, depRecipe := archArtifact(t, "samtools/1.21", "s390x")
	vendor(t, root, dep, depRecipe)
	data := newArtifact(t, "index/1.0", "echo index\n", edge(dep))
	dataPath := vendor(t, root, data, "echo index\n")

	l := lock.New()
	l.Pins["index/1.0"] = pinOf(dataPath)

	plan := Compute(root, l, Options{lookup: installed("index/1.0")})
	if !plan.Complete() {
		t.Fatalf("a foreign-arch input nothing needs refused the plan: %v", plan.Problems)
	}
}

// A fetch downloads a finished artifact and opens none of its inputs, so it
// does not drag them in either.
func TestComputeDoesNotMaterializeInputsForAFetch(t *testing.T) {
	root := projectRoot(t)
	dep := newArtifact(t, "samtools/1.21", "echo old\n")
	vendor(t, root, dep, "echo old\n")
	data := newArtifact(t, "index/1.0", "echo index\n", edge(dep))
	dataPath := vendor(t, root, data, "echo index\n")

	l := lock.New()
	l.Pins["index/1.0"] = pinOf(dataPath)
	digest := "sha256:" + strings.Repeat("b", 64)
	if err := l.AddRemote(dataPath, lock.Remote{Repository: "ghcr.io/x/index", ManifestDigest: digest}); err != nil {
		t.Fatal(err)
	}

	plan := Compute(root, l, Options{lookup: nothingInstalled})
	if len(plan.Steps) != 1 || plan.Steps[0].Action != ActionFetch {
		t.Fatalf("steps = %#v, want only the fetch", plan.Steps)
	}
}

// A build input is resolved by the role its edge records, not by its own keys:
// what may stand in is whatever leaves the dependent's equivalence unchanged.
func TestComputeResolvesABuildInputByItsEdgeRole(t *testing.T) {
	root := projectRoot(t)
	dep := newArtifact(t, "samtools/1.21", "echo samtools\n")
	vendor(t, root, dep, "echo samtools\n")
	data := newArtifact(t, "grch38/index", "echo index\n", history(dep))
	dataPath := vendor(t, root, data, "echo index\n")

	l := lock.New()
	l.Pins["grch38/index"] = pinOf(dataPath)

	var asked meta.Dependency
	plan := Compute(root, l, Options{
		lookup: nothingInstalled,
		lookupInput: func(got meta.Dependency, _ Match, _ []string) (store.Candidate, bool) {
			asked = got
			// A different version entirely, which a history edge admits.
			return store.Candidate{Name: "samtools/1.25", Path: "/images/samtools--1.25.sqf",
				Layout: store.LayoutFlat}, true
		},
	})
	if asked.Role != meta.RoleHistory || asked.Name != "samtools/1.21" {
		t.Fatalf("edge = %#v, want the recorded history edge", asked)
	}
	byName := steps(plan)
	if got := byName["samtools/1.21"].Action; got != ActionAdopt {
		t.Errorf("input action = %q, want adopt — a newer version satisfies a history edge", got)
	}
	if got := byName["samtools/1.21"].Path; got != "/images/samtools--1.25.sqf" {
		t.Errorf("input path = %q, want the substitute", got)
	}
	if got := byName["grch38/index"].Action; got != ActionBuild {
		t.Errorf("dependent action = %q, want build", got)
	}
}

// A pin answers for its own keys however it is also depended on: someone
// asked for it by name, so the edge's latitude does not apply.
func TestComputeResolvesASelectionByItsOwnKeys(t *testing.T) {
	root := projectRoot(t)
	dep := newArtifact(t, "samtools/1.21", "echo samtools\n")
	depPath := vendor(t, root, dep, "echo samtools\n")
	data := newArtifact(t, "grch38/index", "echo index\n", history(dep))
	dataPath := vendor(t, root, data, "echo index\n")

	l := lock.New()
	l.Pins["grch38/index"] = pinOf(dataPath)
	l.Pins["samtools/1.21"] = pinOf(depPath)

	plan := Compute(root, l, Options{
		lookup: installed("samtools/1.21"),
		lookupInput: func(meta.Dependency, Match, []string) (store.Candidate, bool) {
			t.Error("a pinned artifact was resolved as a build input")
			return store.Candidate{}, false
		},
	})
	if got := steps(plan)["samtools/1.21"]; !got.Direct || got.Action != ActionAdopt {
		t.Fatalf("step = %#v, want a direct adoption", got)
	}
}

// One artifact depended on at two roles must satisfy the stricter claim, or the
// dependent that pinned its version would find its equivalence moved.
//
// App-versus-history is the case that arises: key.Role reads the dependent's
// name, so star/2.7.11b is an app to star/2.7.11b/index and history to
// grch38/star-gencode49. Data is never in tension with either — a data-typed
// dependency is always RoleData, which key generation enforces.
func TestInboundEdgesKeepsTheStrictestRole(t *testing.T) {
	root := projectRoot(t)
	shared := newArtifact(t, "star/2.7.11b", "echo star\n")
	vendor(t, root, shared, "echo star\n")
	loose := newArtifact(t, "grch38/star-gencode49", "echo loose\n", history(shared))
	vendor(t, root, loose, "echo loose\n")
	strict := newArtifact(t, "star/2.7.11b/index", "echo strict\n", edge(shared))
	vendor(t, root, strict, "echo strict\n")

	l := lock.New()
	l.Pins["grch38/star-gencode49"] = pinOf(lock.EntryPath(entryName(loose)))
	l.Pins["star/2.7.11b/index"] = pinOf(lock.EntryPath(entryName(strict)))

	verified, problems := lock.Verify(root, l)
	if len(problems) > 0 {
		t.Fatalf("problems = %v", problems)
	}
	got, ok := inboundEdges(verified)[lock.EntryPath(entryName(shared))]
	if !ok {
		t.Fatal("the shared dependency has no inbound edge")
	}
	if got.Role != meta.RoleApp {
		t.Fatalf("role = %q, want the stricter app claim", got.Role)
	}
}

// history is one dependency edge demoted to build history; edge() is the app
// case, and a data edge is only valid on a data-typed dependency.
func history(manifest meta.Manifest) meta.Dependency {
	dep := edge(manifest)
	dep.Role = meta.RoleHistory
	return dep
}

// The base pin has no dependency edge — no #DEP: may name an os artifact — so
// topological order alone leaves it wherever it falls; a conda or script
// build's own root resolution (build.LockedSpec.Base) needs it to have
// already run.
func TestComputePutsTheBaseStepFirst(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "aaa/1.0", "echo aaa\n")
	appPath := vendor(t, root, app, "echo aaa\n")
	base := newArtifact(t, "ubuntu24/base", "echo base\n")
	basePath := vendor(t, root, base, "echo base\n")

	l := lock.New()
	l.Pins["aaa/1.0"] = pinOf(appPath)
	l.Pins[lock.BaseKey] = pinOf(basePath)

	plan := Compute(root, l, Options{lookup: nothingInstalled})
	if !plan.Complete() {
		t.Fatalf("problems: %v", plan.Problems)
	}
	if len(plan.Steps) != 2 || plan.Steps[0].Artifact != basePath {
		t.Fatalf("steps = %#v, want the base step first", plan.Steps)
	}
}

// A submitted job re-enters Compute with --only set for one artifact. The
// base is never in anyone's dependency closure, yet the job still has to
// resolve its own root the way an unrestricted restore does.
func TestComputeKeepsTheBaseUnderOnly(t *testing.T) {
	root := projectRoot(t)
	app := newArtifact(t, "aaa/1.0", "echo aaa\n")
	appPath := vendor(t, root, app, "echo aaa\n")
	base := newArtifact(t, "ubuntu24/base", "echo base\n")
	basePath := vendor(t, root, base, "echo base\n")

	l := lock.New()
	l.Pins["aaa/1.0"] = pinOf(appPath)
	l.Pins[lock.BaseKey] = pinOf(basePath)

	plan := Compute(root, l, Options{lookup: nothingInstalled, Only: appPath})
	if !plan.Complete() {
		t.Fatalf("problems: %v", plan.Problems)
	}
	if len(plan.Steps) != 2 || plan.Steps[0].Artifact != basePath || plan.Steps[1].Artifact != appPath {
		t.Fatalf("steps = %#v, want the base kept and ordered first even under --only", plan.Steps)
	}
}

// Pins narrows a restore to the pins named, what they depend on and the root.
func TestComputeNarrowsToPins(t *testing.T) {
	root := projectRoot(t)
	dep := newArtifact(t, "zlib/1.3", "echo zlib\n")
	depPath := vendor(t, root, dep, "echo zlib\n")
	wanted := newArtifact(t, "index/1.0", "echo index\n", edge(dep))
	wantedPath := vendor(t, root, wanted, "echo index\n")
	other := newArtifact(t, "samtools/1.23.1", "echo samtools\n")
	otherPath := vendor(t, root, other, "echo samtools\n")
	base := newArtifact(t, "ubuntu24/base", "echo base\n")
	basePath := vendor(t, root, base, "echo base\n")

	l := lock.New()
	l.Pins["index/1.0"] = pinOf(wantedPath)
	l.Pins["samtools/1.23.1"] = pinOf(otherPath)
	l.Pins[lock.BaseKey] = pinOf(basePath)

	plan := Compute(root, l, Options{lookup: nothingInstalled, Pins: []string{"index/1.0"}})
	if !plan.Complete() {
		t.Fatalf("problems: %v", plan.AllProblems())
	}
	var got []string
	for _, step := range plan.Steps {
		got = append(got, step.Artifact)
	}
	if want := []string{basePath, depPath, wantedPath}; !slices.Equal(got, want) {
		t.Errorf("steps = %v, want %v", got, want)
	}

	for _, key := range []string{"absent/1.0", "zlib/1.3"} {
		plan = Compute(root, l, Options{lookup: nothingInstalled, Pins: []string{key}})
		if plan.Runnable() || !slices.ContainsFunc(plan.AllProblems(), func(p string) bool { return strings.Contains(p, key+" is not a pin this restore covers") }) {
			t.Errorf("%s: %v; want it refused as no pin, a dependency included", key, plan.AllProblems())
		}
	}
}

// --only is what a submitted job carries: the artifact it was sent for, plus
// what that artifact needs to be built.
func TestComputeRestrictsToOneArtifactAndItsClosure(t *testing.T) {
	root := projectRoot(t)
	dep := newArtifact(t, "zlib/1.3", "echo zlib\n")
	depPath := vendor(t, root, dep, "echo zlib\n")
	wanted := newArtifact(t, "index/1.0", "echo index\n", edge(dep))
	wantedPath := vendor(t, root, wanted, "echo index\n")
	other := newArtifact(t, "samtools/1.23.1", "echo samtools\n")
	otherPath := vendor(t, root, other, "echo samtools\n")

	l := lock.New()
	l.Pins["index/1.0"] = pinOf(wantedPath)
	l.Pins["samtools/1.23.1"] = pinOf(otherPath)

	plan := Compute(root, l, Options{lookup: nothingInstalled, Only: wantedPath})
	if !plan.Complete() {
		t.Fatalf("problems: %v", plan.Problems)
	}
	byName := steps(plan)
	if len(plan.Steps) != 2 {
		t.Fatalf("steps = %v, want only the named artifact and its dependency", byName)
	}
	if _, ok := byName["samtools/1.23.1"]; ok {
		t.Error("an unrelated pin survived --only")
	}
	if got := byName["zlib/1.3"]; got.Artifact != depPath {
		t.Errorf("the dependency was dropped: %#v", got)
	}
}

// A pin that is also a dependency stays a pin: narrowing what a
// restore covers says nothing about what its members are.
func TestComputeKeepsDirectnessUnderOnly(t *testing.T) {
	root := projectRoot(t)
	dep := newArtifact(t, "zlib/1.3", "echo zlib\n")
	depPath := vendor(t, root, dep, "echo zlib\n")
	wanted := newArtifact(t, "index/1.0", "echo index\n", edge(dep))
	wantedPath := vendor(t, root, wanted, "echo index\n")

	l := lock.New()
	l.Pins["index/1.0"] = pinOf(wantedPath)
	l.Pins["zlib/1.3"] = pinOf(depPath)

	plan := Compute(root, l, Options{lookup: nothingInstalled, Only: wantedPath})
	if got := steps(plan)["zlib/1.3"]; !got.Direct {
		t.Errorf("a selected dependency became a build dependency under --only: %#v", got)
	}
}

func TestComputeRefusesAnOnlyItDoesNotCover(t *testing.T) {
	root := projectRoot(t)
	wanted := newArtifact(t, "index/1.0", "echo index\n")
	wantedPath := vendor(t, root, wanted, "echo index\n")

	l := lock.New()
	l.Pins["index/1.0"] = pinOf(wantedPath)

	plan := Compute(root, l, Options{lookup: nothingInstalled, Only: "provenance/absent"})
	if plan.Complete() {
		t.Fatal("--only naming nothing was accepted")
	}
	if len(plan.Steps) != 0 {
		t.Errorf("steps = %v, want none planned", plan.Steps)
	}
}

// A problem belonging to an artifact --only excluded is not this restore's.
func TestComputeDropsProblemsFromOutsideOnly(t *testing.T) {
	root := projectRoot(t)
	wanted := newArtifact(t, "index/1.0", "echo index\n")
	wantedPath := vendor(t, root, wanted, "echo index\n")
	interactive := newArtifact(t, "genome/1.0", "echo genome\n")
	interactive.Source.RequiresInput = true
	interactivePath := vendor(t, root, interactive, "echo genome\n")

	l := lock.New()
	l.Pins["index/1.0"] = pinOf(wantedPath)
	l.Pins["genome/1.0"] = pinOf(interactivePath)

	if plan := Compute(root, l, Options{lookup: nothingInstalled}); plan.Complete() {
		t.Fatal("the interactive rebuild was expected to be a problem")
	}
	plan := Compute(root, l, Options{lookup: nothingInstalled, Only: wantedPath})
	if !plan.Complete() {
		t.Errorf("problems from outside --only were reported: %v", plan.Problems)
	}
}

// stepsFor returns every step for one artifact path, since a name can be shared
// by two identities and a path by two destinations.
func stepsFor(plan *Plan, artifact string) []Step {
	var out []Step
	for _, step := range plan.Steps {
		if step.Artifact == artifact {
			out = append(out, step)
		}
	}
	return out
}

// Two identities of one name contend for the bare name. It belongs to the
// pin, not to whatever a rebuild happened to need — and dependencies are
// built first, so build order alone would decide it backwards.
func TestComputeGivesTheFlatNameToTheSelectionNotTheBuildDependency(t *testing.T) {
	root := projectRoot(t)
	older := newArtifact(t, "samtools/1.23.1", "echo older\n")
	olderPath := vendor(t, root, older, "echo older\n")
	genome := newArtifact(t, "grch38/genome", "echo genome\n", edge(older))
	genomePath := vendor(t, root, genome, "echo genome\n")
	selected := newArtifact(t, "samtools/1.23.1", "echo selected\n")
	selectedPath := vendor(t, root, selected, "echo selected\n")

	l := lock.New()
	l.Pins["grch38/genome"] = pinOf(genomePath)
	l.Pins["samtools/1.23.1"] = pinOf(selectedPath)

	plan := Compute(root, l, Options{lookup: nothingInstalled, KeepBuildDeps: true})
	if !plan.Complete() {
		t.Fatalf("problems: %v", plan.Problems)
	}
	dependency := stepsFor(plan, olderPath)
	if len(dependency) != 1 {
		t.Fatalf("steps for the build dependency = %v", dependency)
	}
	if !dependency[0].StoreOnly {
		t.Error("the build dependency was left free to take the name its pin answers to")
	}
	pin := stepsFor(plan, selectedPath)
	if len(pin) != 1 || pin[0].StoreOnly {
		t.Errorf("the pin yielded its own name: %#v", pin)
	}
}

// Nothing else claims the name, so the dependency is entitled to it.
func TestComputeLeavesAnUncontestedBuildDependencyFlat(t *testing.T) {
	root := projectRoot(t)
	dep := newArtifact(t, "zlib/1.3", "echo zlib\n")
	depPath := vendor(t, root, dep, "echo zlib\n")
	genome := newArtifact(t, "grch38/genome", "echo genome\n", edge(dep))
	genomePath := vendor(t, root, genome, "echo genome\n")

	l := lock.New()
	l.Pins["grch38/genome"] = pinOf(genomePath)

	plan := Compute(root, l, Options{lookup: nothingInstalled, KeepBuildDeps: true})
	if got := stepsFor(plan, depPath); len(got) != 1 || got[0].StoreOnly {
		t.Errorf("an uncontested build dependency was pushed into the store: %#v", got)
	}
}

// A discarded build dependency is never installed, so it has no name to yield.
func TestComputeLeavesADiscardedBuildDependencyUnmarked(t *testing.T) {
	root := projectRoot(t)
	older := newArtifact(t, "samtools/1.23.1", "echo older\n")
	olderPath := vendor(t, root, older, "echo older\n")
	genome := newArtifact(t, "grch38/genome", "echo genome\n", edge(older))
	genomePath := vendor(t, root, genome, "echo genome\n")
	selected := newArtifact(t, "samtools/1.23.1", "echo selected\n")
	selectedPath := vendor(t, root, selected, "echo selected\n")

	l := lock.New()
	l.Pins["grch38/genome"] = pinOf(genomePath)
	l.Pins["samtools/1.23.1"] = pinOf(selectedPath)

	plan := Compute(root, l, Options{lookup: nothingInstalled})
	if got := stepsFor(plan, olderPath); len(got) != 1 || got[0].StoreOnly {
		t.Errorf("a transient step was marked store-only: %#v", got)
	}
}
