package project

import (
	"context"
	"encoding/json"
	"github.com/condatainer/condatainer/internal/runtime/mount/mounttest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/capsule"
	"github.com/condatainer/condatainer/internal/artifact/key"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/module"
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

func vendor(t *testing.T, root, name, recipe string) (string, meta.Manifest) {
	t.Helper()
	return vendorFor(t, root, name, recipe, meta.NativeArch())
}

// vendorFor is vendor built for one architecture.
func vendorFor(t *testing.T, root, name, recipe, arch string) (string, meta.Manifest) {
	t.Helper()
	manifest := meta.Manifest{
		SchemaVersion: meta.SchemaVersion,
		Name:          name,
		Type:          artifact.TypeApp,
		BuildType:     "script",
		Platform:      meta.Platform{OS: "linux", Arch: arch},
		Source:        meta.Source{Files: []string{meta.RecipeFileName}},
	}
	derived, err := key.Generate(manifest, key.Sources{meta.RecipeFileName: []byte(recipe)})
	if err != nil {
		t.Fatal(err)
	}
	manifest.Keys = derived.Keys()
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	relative, err := lock.StageEntry(root, capsule.EntryName(name, manifest.Keys.Identity.Digest()),
		map[string][]byte{meta.FileName: data, meta.RecipeFileName: []byte(recipe)})
	if err != nil {
		t.Fatal(err)
	}
	return relative, manifest
}

func present(name, path string) LookupFunc {
	return func(got string, keys meta.Keys, _ Match, _ []string) (store.Candidate, bool) {
		if got != name {
			return store.Candidate{}, false
		}
		return store.Candidate{Name: got, Path: path, Identity: keys.Identity, Equiv: keys.Equiv}, true
	}
}

func absent(string, meta.Keys, Match, []string) (store.Candidate, bool) {
	return store.Candidate{}, false
}

func absentAt(string, string, meta.Keys, Match) (store.Candidate, bool) {
	return store.Candidate{}, false
}

func TestResolveMountsALockedName(t *testing.T) {
	root := projectRoot(t)
	relative, _ := vendor(t, root, "star/2.7.11b", "echo star\n")
	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(relative)
	requests := []lock.Request{{Key: "star/2.7.11b", Kind: lock.KindName}}

	got, err := Resolve(context.Background(), root, l, requests, ResolveOptions{lookup: present("star/2.7.11b", "/images/star.sqf")})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Complete() {
		t.Fatalf("unresolved: %#v", got.Unresolved)
	}
	if len(got.Mounts) != 1 || got.Mounts[0].Path != "/images/star.sqf" {
		t.Fatalf("mounts = %#v", got.Mounts)
	}
	if got.Mounts[0].Identity == "" {
		t.Error("the locked identity was not reported")
	}
}

// A pin another architecture alone answers is unresolved here, and says what to run.
func TestResolveReportsAPinWithNoArtifactForThisMachine(t *testing.T) {
	root := projectRoot(t)
	other := "arm64"
	if meta.NativeArch() == "arm64" {
		other = "amd64"
	}
	relative, _ := vendorFor(t, root, "star/2.7.11b", "echo star\n", other)
	l := lock.New()
	l.Pins["star/2.7.11b"] = lock.PinEntry{Artifacts: map[string]string{other: relative}}
	requests := []lock.Request{{Key: "star/2.7.11b", Kind: lock.KindName}}

	got, err := Resolve(context.Background(), root, l, requests, ResolveOptions{lookup: present("star/2.7.11b", "/images/star.sqf")})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Unresolved) != 1 || !strings.Contains(got.Unresolved[0].Reason, "project lock") {
		t.Fatalf("unresolved = %#v, want one that says to run `project lock`", got.Unresolved)
	}
}

// Inside a project an unsatisfiable declaration is always an error. Falling back
// to whatever answers to the name is the failure a lock exists to prevent.
func TestResolveRefusesRatherThanFallingBackToTheName(t *testing.T) {
	root := projectRoot(t)
	relative, _ := vendor(t, root, "star/2.7.11b", "echo star\n")
	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(relative)
	requests := []lock.Request{{Key: "star/2.7.11b", Kind: lock.KindName}}

	got, err := Resolve(context.Background(), root, l, requests, ResolveOptions{lookup: absent})
	if err != nil {
		t.Fatal(err)
	}
	if got.Complete() {
		t.Fatal("resolution succeeded with nothing available")
	}
	if len(got.Mounts) != 0 {
		t.Errorf("mounts = %#v, want none", got.Mounts)
	}
	if !got.Unresolved[0].Missing || !strings.HasPrefix(got.Unresolved[0].Note, "pinned at ") {
		t.Errorf("unresolved = %+v, want it missing, with its pin", got.Unresolved[0])
	}
}

// A declaration with no pin that is not resolved live cannot be mounted, and `project restore` cannot supply it.
func TestResolveReportsAnUnpinnedDeclaration(t *testing.T) {
	root := projectRoot(t)
	l := lock.New()
	requests := []lock.Request{{Key: "star/2.7.11b", Kind: lock.KindName}}

	got, err := Resolve(context.Background(), root, l, requests, ResolveOptions{lookup: absent})
	if err != nil {
		t.Fatal(err)
	}
	if got.Complete() {
		t.Fatal("an unpinned declaration resolved")
	}
	if got.Unresolved[0].Reason != "not pinned" || strings.Contains(got.Refusal().Error(), "project restore") {
		t.Errorf("unresolved = %+v, refusal = %v, want not pinned and no restore", got.Unresolved[0], got.Refusal())
	}
}

// A bare name no pin answers resolves live when LiveResolve is set, the same
// as it would outside a project — never claimed to be pinned, so nothing was
// promised and broken.
func TestResolveLiveResolvesALooseNameWhenEnabled(t *testing.T) {
	root := projectRoot(t)
	imagesDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(imagesDir, "samtools--1.22.1.sqf"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	prevSources := config.Global.Sources
	config.Global.Sources = nil
	config.ResetCatalog()
	t.Cleanup(func() {
		config.Global.Sources = prevSources
		config.ResetCatalog()
	})

	l := lock.New()
	requests := []lock.Request{{Key: "samtools", Kind: lock.KindName, Dep: module.Dep{Name: "samtools"}}}

	got, err := Resolve(context.Background(), root, l, requests,
		ResolveOptions{lookup: absent, LiveResolve: true, SearchDirs: []string{imagesDir}})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Complete() {
		t.Fatalf("unresolved: %#v", got.Unresolved)
	}
	want := filepath.Join(imagesDir, "samtools--1.22.1.sqf")
	if len(got.Mounts) != 1 || got.Mounts[0].Path != want || got.Mounts[0].Name != "samtools/1.22.1" {
		t.Fatalf("mounts = %#v, want a live mount at %s", got.Mounts, want)
	}
	if !got.Mounts[0].Live {
		t.Error("Live was not set on a live-resolved mount")
	}
}

// The same unpinned bare name still refuses without LiveResolve — the fixed
// requirements a project resolves for (a helper's required overlays, the
// project's own root) never opt into it.
func TestResolveRefusesALooseNameWhenLiveResolveDisabled(t *testing.T) {
	root := projectRoot(t)
	imagesDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(imagesDir, "samtools--1.22.1.sqf"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	l := lock.New()
	requests := []lock.Request{{Key: "samtools", Kind: lock.KindName, Dep: module.Dep{Name: "samtools"}}}

	got, err := Resolve(context.Background(), root, l, requests,
		ResolveOptions{lookup: absent, SearchDirs: []string{imagesDir}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Complete() {
		t.Fatal("resolved live without LiveResolve set")
	}
}

// A path pin is verified at its declared project path, not in the store.
func TestResolveAnchorsAPathSelectionOnTheProjectRoot(t *testing.T) {
	root := projectRoot(t)
	relative, _ := vendor(t, root, "tool/1.0", "echo tool\n")
	l := lock.New()
	l.Pins[lock.PathPrefix+"overlays/tool.sqf"] = pinOf(relative)
	requests := []lock.Request{{
		Key: lock.PathPrefix + "overlays/tool.sqf", Kind: lock.KindPath, Path: "overlays/tool.sqf",
	}}

	want := filepath.Join(root, "overlays", "tool.sqf")
	var asked string
	lookupAt := func(path, name string, keys meta.Keys, _ Match) (store.Candidate, bool) {
		asked = path
		return store.Candidate{Name: name, Path: path, Identity: keys.Identity, Equiv: keys.Equiv}, true
	}

	got, err := Resolve(context.Background(), root, l, requests, ResolveOptions{lookup: absent, lookupAt: lookupAt})
	if err != nil {
		t.Fatal(err)
	}
	if asked != want {
		t.Fatalf("looked at %q, want the project-root anchored %q", asked, want)
	}
	if !got.Complete() || got.Mounts[0].Path != want {
		t.Fatalf("mounts = %#v", got.Mounts)
	}
}

// A path pinned under its root-relative fallback key is verified at the
// location that key names, not at the script-relative text as scanned.
func TestResolveMountsAPathPinnedUnderTheFallbackKey(t *testing.T) {
	root := projectRoot(t)
	relative, _ := vendor(t, root, "tool/1.0", "echo tool\n")
	l := lock.New()
	l.Pins[lock.PathPrefix+"xxx.sqf"] = pinOf(relative)
	requests := []lock.Request{{
		Key: lock.PathPrefix + "steps1/xxx.sqf", Fallback: lock.PathPrefix + "xxx.sqf",
		Kind: lock.KindPath, Path: "steps1/xxx.sqf", Scripts: []string{"steps1/run.sh"},
	}}

	want := filepath.Join(root, "xxx.sqf")
	var asked string
	lookupAt := func(path, name string, keys meta.Keys, _ Match) (store.Candidate, bool) {
		asked = path
		return store.Candidate{Name: name, Path: path, Identity: keys.Identity, Equiv: keys.Equiv}, true
	}

	got, err := Resolve(context.Background(), root, l, requests, ResolveOptions{lookup: absent, lookupAt: lookupAt})
	if err != nil {
		t.Fatal(err)
	}
	if asked != want {
		t.Fatalf("looked at %q, want the fallback location %q", asked, want)
	}
	if !got.Complete() || got.Mounts[0].Path != want {
		t.Fatalf("mounts = %#v", got.Mounts)
	}
}

// An unpinnable declaration is mounted as the literal path it names, and a
// project-relative one is still anchored on the root.
func TestResolveMountsUnpinnableDeclarationsLiterally(t *testing.T) {
	root := projectRoot(t)
	l := lock.New()
	requests := []lock.Request{
		{Key: lock.PathPrefix + "env.img", Kind: lock.KindWritable, Path: "env.img"},
		{Key: lock.PathPrefix + "/shared/genome.sqf", Kind: lock.KindExternal, Path: "/shared/genome.sqf"},
	}

	got, err := Resolve(context.Background(), root, l, requests, ResolveOptions{lookup: absent, lookupAt: absentAt})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Complete() {
		t.Fatalf("unresolved: %#v", got.Unresolved)
	}
	if len(got.Mounts) != 2 {
		t.Fatalf("mounts = %#v", got.Mounts)
	}
	if got.Mounts[0].Path != filepath.Join(root, "env.img") || !got.Mounts[0].Unpinned {
		t.Errorf("writable mount = %#v, want it anchored on the root", got.Mounts[0])
	}
	if got.Mounts[1].Path != "/shared/genome.sqf" {
		t.Errorf("external mount = %#v, want the path as written", got.Mounts[1])
	}
}

// Every returned path is absolute: the runtime resolves a relative overlay
// against the process working directory, which a scheduler chooses.
func TestResolveReturnsAbsolutePaths(t *testing.T) {
	root := projectRoot(t)
	l := lock.New()
	requests := []lock.Request{
		{Key: lock.PathPrefix + "env.img", Kind: lock.KindWritable, Path: "env.img"},
	}
	got, err := Resolve(context.Background(), root, l, requests, ResolveOptions{lookup: absent, lookupAt: absentAt})
	if err != nil {
		t.Fatal(err)
	}
	for _, mount := range got.Mounts {
		if !filepath.IsAbs(mount.Path) {
			t.Errorf("mount %q is relative", mount.Path)
		}
	}
}

// An unsound lock is reported, never resolved around.
func TestResolveReportsAnInvalidLock(t *testing.T) {
	root := projectRoot(t)
	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf("provenance/star--2.7.11b@000000000000")
	requests := []lock.Request{{Key: "star/2.7.11b", Kind: lock.KindName}}

	got, err := Resolve(context.Background(), root, l, requests, ResolveOptions{lookup: absent})
	if err != nil {
		t.Fatal(err)
	}
	if got.Complete() {
		t.Fatal("an invalid lock resolved")
	}
}

// An equivalent substitution is reported, never silent.
func TestResolveReportsASubstitution(t *testing.T) {
	root := projectRoot(t)
	relative, manifest := vendor(t, root, "star/2.7.11b", "echo star\n")
	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(relative)
	requests := []lock.Request{{Key: "star/2.7.11b", Kind: lock.KindName}}

	other := meta.KeyRef{Scheme: manifest.Keys.Identity.Scheme, SHA256: strings.Repeat("e", 64)}
	lookup := func(name string, keys meta.Keys, _ Match, _ []string) (store.Candidate, bool) {
		return store.Candidate{Name: name, Path: "/images/star.sqf", Identity: other, Equiv: keys.Equiv}, true
	}

	got, err := Resolve(context.Background(), root, l, requests, ResolveOptions{lookup: lookup})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Complete() {
		t.Fatalf("unresolved: %#v", got.Unresolved)
	}
	if got.Mounts[0].Found != other.Digest() {
		t.Errorf("substitution was not reported: %#v", got.Mounts[0])
	}
}

// A pinnable kind always needs a pin. Nothing in a script opts out of one, so a
// project path with no pin does not resolve.
func TestResolveRequiresAPinForAPinnablePath(t *testing.T) {
	root := projectRoot(t)
	l := lock.New()
	requests := []lock.Request{{
		Key: lock.PathPrefix + "overlays/tool.sqf", Kind: lock.KindPath, Path: "overlays/tool.sqf",
	}}

	got, err := Resolve(context.Background(), root, l, requests, ResolveOptions{lookup: absent, lookupAt: absentAt})
	if err != nil {
		t.Fatal(err)
	}
	if got.Complete() {
		t.Fatal("a project path resolved with no pin")
	}
}

// The tool name is the dependency name without its version, which is what a
// history edge is allowed to match at any version.
func TestToolNameDropsTheVersion(t *testing.T) {
	for input, want := range map[string]string{
		"samtools/1.21":         "samtools",
		"grch38/genome/gencode": "grch38/genome",
		"ubuntu24/pytorch/2.9":  "ubuntu24/pytorch",
		// A dep recorded without a version is already just the tool.
		"samtools": "samtools",
	} {
		if got := toolName(input); got != want {
			t.Errorf("toolName(%q) = %q, want %q", input, got, want)
		}
	}
}

// Under an identity project nothing but the recorded identity is accepted, whatever
// the edge's role says: ScriptIdentityV1 hashes dependency identities, so a
// substitution would produce a dependent the mode rejects anyway.
func TestLookupInputRefusesASubstituteUnderMatchIdentity(t *testing.T) {
	dep := meta.Dependency{
		Name: "samtools/1.21", Role: meta.RoleHistory,
		Identity: meta.KeyRef{Scheme: "script-identity-v1", SHA256: strings.Repeat("a", 64)},
		Equiv:    meta.KeyRef{Scheme: "script-equiv-v1", SHA256: strings.Repeat("b", 64)},
	}
	// An empty images root, so only the exact-identity probe can answer.
	if _, ok := LookupInput(dep, MatchIdentity, []string{t.TempDir()}); ok {
		t.Fatal("a substitute was accepted under an identity project")
	}
}

// A caller that sets no mode is held to the lock's, so run and exec refuse what
// restore would have refused.
func TestResolveUsesTheLocksMatchMode(t *testing.T) {
	root := projectRoot(t)
	relative, _ := vendor(t, root, "star/2.7.11b", "echo star\n")
	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(relative)
	l.Match = lock.MatchIdentity
	requests := []lock.Request{{Key: "star/2.7.11b", Kind: lock.KindName}}

	var seen Match
	spy := func(_ string, _ meta.Keys, match Match, _ []string) (store.Candidate, bool) {
		seen = match
		return store.Candidate{}, false
	}
	if _, err := Resolve(context.Background(), root, l, requests, ResolveOptions{lookup: spy}); err != nil {
		t.Fatal(err)
	}
	if seen != MatchIdentity {
		t.Errorf("lookup ran under %q, want the lock's identity", seen)
	}
	if _, err := Resolve(context.Background(), root, l, requests, ResolveOptions{Match: MatchEquivalence, lookup: spy}); err != nil {
		t.Fatal(err)
	}
	if seen != MatchEquivalence {
		t.Errorf("an explicit mode did not win: %q", seen)
	}
}

// One scan answers both questions of a lookup: the exact identity first, then
// under MatchEquivalence the sorted first build that can stand in for it.
func TestLookupInPicksTheExactIdentityThenAnEquivalentBuild(t *testing.T) {
	key := func(scheme, digest string) meta.KeyRef { return meta.KeyRef{Scheme: scheme, SHA256: digest} }
	identity := func(d string) meta.KeyRef { return key("script-identity-v1", strings.Repeat(d, 64)) }
	equiv := func(d string) meta.KeyRef { return key("script-equiv-v1", strings.Repeat(d, 64)) }
	report := store.Report{Candidates: []store.Candidate{
		{Name: "star/2.7", Path: "/images/store/star--2.7@bbbbbbbbbbbb.sqf", Identity: identity("b"), Equiv: equiv("e")},
		{Name: "star/2.7", Path: "/images/star--2.7.sqf", Identity: identity("a"), Equiv: equiv("e")},
		{Name: "star/2.7", Path: "/images/store/star--2.7@cccccccccccc.sqf", Identity: identity("c"), Equiv: equiv("f")},
	}}
	locked := func(i, e meta.KeyRef) meta.Keys { return meta.Keys{Identity: i, Equiv: e} }

	exact, ok := lookupIn(report, "star/2.7", locked(identity("c"), equiv("f")), MatchEquivalence)
	if !ok || exact.Identity != identity("c") {
		t.Errorf("exact identity = %#v, %v", exact, ok)
	}
	substitute, ok := lookupIn(report, "star/2.7", locked(identity("z"), equiv("e")), MatchEquivalence)
	if !ok || substitute.Path != "/images/star--2.7.sqf" {
		t.Errorf("equivalent build = %#v, %v; want the sorted first", substitute, ok)
	}
	if _, ok := lookupIn(report, "star/2.7", locked(identity("z"), equiv("e")), MatchIdentity); ok {
		t.Error("an equivalent build was accepted under MatchIdentity")
	}
	if _, ok := lookupIn(report, "star/2.7", locked(identity("z"), equiv("x")), MatchEquivalence); ok {
		t.Error("a build with another equivalence key was accepted")
	}
}

// A launch resolves through the uncached lookup, a scan through the cached one,
// and an injected lookup wins over both.
func TestResolverFollowsTheUncachedOption(t *testing.T) {
	same := func(a, b LookupFunc) bool { return reflect.ValueOf(a).Pointer() == reflect.ValueOf(b).Pointer() }
	if !same(ResolveOptions{}.resolver(), LookupLocal) {
		t.Error("the default resolver is not LookupLocal")
	}
	if !same(ResolveOptions{Uncached: true}.resolver(), LookupLocalUncached) {
		t.Error("Uncached did not select LookupLocalUncached")
	}
	if !same(ResolveOptions{Uncached: true, lookup: absent}.resolver(), absent) {
		t.Error("an injected lookup did not win")
	}
}

// A pinned build is looked up in the project's own images directory before the configured roots.
func TestResolveLooksForAPinInTheProjectFirst(t *testing.T) {
	root := projectRoot(t)
	relative, _ := vendor(t, root, "star/2.7.11b", "echo star\n")
	current := &lock.Lock{Pins: map[string]lock.PinEntry{"star/2.7.11b": pinOf(relative)}}
	requests := []lock.Request{{Key: "star/2.7.11b", Kind: lock.KindName}}

	var searched []string
	record := func(_ string, _ meta.Keys, _ Match, dirs []string) (store.Candidate, bool) {
		searched = dirs
		return store.Candidate{Path: "/images/star.sqf"}, true
	}
	if _, err := Resolve(context.Background(), root, current, requests, ResolveOptions{lookup: record}); err != nil {
		t.Fatal(err)
	}
	want := append([]string{filepath.Join(root, lock.DirName, "images")}, config.GetImageSearchPaths()...)
	if !reflect.DeepEqual(searched, want) {
		t.Errorf("searched %v, want %v", searched, want)
	}
}

// A line mounted from another line's pin is marked as borrowing it, and a line with its own pin is not.
func TestResolveMarksABorrowedPin(t *testing.T) {
	root := projectRoot(t)
	relative, _ := vendor(t, root, "star/2.7.11b", "echo star\n")
	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(relative)
	for line, borrowed := range map[string]bool{"star/2.7.11b": false, "star": true, "star min=2.7": true} {
		request, reason := lock.ParseDeclaration(line)
		if reason != "" {
			t.Fatal(reason)
		}
		got, err := Resolve(context.Background(), root, l, []lock.Request{request}, ResolveOptions{lookup: present("star/2.7.11b", "/images/star.sqf")})
		if err != nil || len(got.Mounts) != 1 || got.Mounts[0].Borrowed != borrowed {
			t.Errorf("%q: resolution = %+v, %v, want Borrowed %v", line, got, err, borrowed)
		}
	}
}

// type= passes over an installed overlay of another type, and the name is tried under the distro.
func TestResolveInstalledByType(t *testing.T) {
	dir := t.TempDir()
	app := mounttest.App(t, dir, "r/4.4.3", nil)
	system := mounttest.OS(t, dir, "ubuntu24/r/4.4.3")
	for declaration, want := range map[string]string{
		"r/4.4.3":           app,
		"r/4.4.3 type=app":  app,
		"r/4.4.3 type=os":   system,
		"r/4.4.3 type=data": "",
	} {
		request, reason := lock.ParseDeclaration(declaration)
		if reason != "" {
			t.Fatal(reason)
		}
		mounts, err := ResolveUnlocked(context.Background(), []lock.Request{request},
			ResolveOptions{Distro: "ubuntu24", SearchDirs: []string{dir}})
		if err != nil || len(mounts) != 1 || mounts[0].Path != want {
			t.Errorf("%s = %+v, %v, want %q", declaration, mounts, err, want)
		}
	}
}

// Lines that differ only in type= share a pin, and each resolves by its own type.
func TestResolveKeepsLinesOfTwoTypesApart(t *testing.T) {
	root := projectRoot(t)
	artifactPath, _ := vendor(t, root, "r/4.4.3", "echo r\n")
	l := lock.New()
	l.Pins["r/4.4.3"] = lock.PinEntry{Artifacts: map[string]string{meta.NativeArch(): artifactPath}}
	var requests []lock.Request
	for _, declaration := range []string{"r/4.4.3", "r/4.4.3 type=os"} {
		request, reason := lock.ParseDeclaration(declaration)
		if reason != "" {
			t.Fatal(reason)
		}
		requests = append(requests, request)
	}
	got, err := Resolve(context.Background(), root, l, requests, ResolveOptions{lookup: present("r/4.4.3", "/images/r.sqf")})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Mounts) != 1 || got.Mounts[0].Declaration() != "r/4.4.3" {
		t.Errorf("mounts = %+v", got.Mounts)
	}
	if len(got.Unresolved) != 1 || got.Unresolved[0].Declaration() != "r/4.4.3 type=os" || got.Unresolved[0].Pin != "" {
		t.Errorf("unresolved = %+v", got.Unresolved)
	}
}
