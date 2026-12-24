package build

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/registry"
)

func prebuiltObject(t *testing.T, recipe []byte, endpoint string) *BuildObject {
	t.Helper()
	b := &BuildObject{
		spec: Spec{
			Image: ImageSpec{Name: "demo/1", Type: artifact.TypeApp},
			Source: SourceSpec{Script: &ScriptSource{File: SourceFile{
				Name: meta.RecipeFileName, Data: recipe,
			}}},
		},
		tgt: targetFor(filepath.Join(t.TempDir(), "demo--1.sqf")),
		catalogSource: &catalog.Source{Desc: catalog.Descriptor{OCI: catalog.OCI{
			Registry: endpoint, Audience: "restricted",
		}}},
	}
	b.tgt.Prepared = b.tgt.Path + ".local-cn-1.part"
	b.embedSource(SourceFile{Name: meta.RecipeFileName, Data: recipe})
	return b
}

func TestTryPrebuiltPullsAMatchingArtifact(t *testing.T) {
	b := prebuiltObject(t, []byte("echo demo\n"), "origin.invalid/lab")
	want, err := b.prebuiltEquivalence(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	oldResolve, oldPull := resolvePrebuilt, pullPrebuilt
	t.Cleanup(func() { resolvePrebuilt, pullPrebuilt = oldResolve, oldPull })
	resolvePrebuilt = func(_ context.Context, base, repo string, a registry.Address) (registry.Found, error) {
		if base != "origin.invalid" || repo != "lab" || a.Equiv != want.SHA256 || a.Name != "demo/1" {
			t.Errorf("looked up %s/%s for %+v", base, repo, a)
		}
		return registry.Found{Annotations: annotationsFor(want)}, nil
	}
	pulled := false
	pullPrebuilt = func(_ context.Context, base, repo string, _ ocispec.Descriptor, _ map[string]string, dest string) error {
		pulled = base == "origin.invalid" && repo == "lab" && dest == b.tgt.Prepared
		return os.WriteFile(dest, []byte("prebuilt"), 0o644)
	}

	got, err := b.tryPrebuilt(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got != prebuiltResult(true) || !pulled {
		t.Fatalf("result=%v pulled=%v", got, pulled)
	}
	if data, err := os.ReadFile(b.tgt.Path); err != nil || string(data) != "prebuilt" {
		t.Errorf("installed %q, %v", data, err)
	}
}

func TestTryPrebuiltSkipsAnotherRecipe(t *testing.T) {
	b := prebuiltObject(t, []byte("echo current\n"), "registry.invalid/lab")
	oldResolve, oldPull := resolvePrebuilt, pullPrebuilt
	t.Cleanup(func() { resolvePrebuilt, pullPrebuilt = oldResolve, oldPull })
	resolvePrebuilt = func(context.Context, string, string, registry.Address) (registry.Found, error) {
		return registry.Found{Annotations: annotationsFor(meta.KeyRef{Scheme: "script-equiv-v1", SHA256: "different"})}, nil
	}
	pullPrebuilt = func(context.Context, string, string, ocispec.Descriptor, map[string]string, string) error {
		t.Fatal("pull called for mismatched candidate")
		return nil
	}

	if pulled, err := b.tryPrebuilt(t.Context()); err != nil || pulled {
		t.Fatalf("result=%v error=%v, want a local build", pulled, err)
	}
}

func TestTryPrebuiltFallsBackWhenTheRegistryIsUnavailable(t *testing.T) {
	b := prebuiltObject(t, []byte("echo demo\n"), "origin.invalid/lab")
	oldResolve := resolvePrebuilt
	t.Cleanup(func() { resolvePrebuilt = oldResolve })
	resolvePrebuilt = func(context.Context, string, string, registry.Address) (registry.Found, error) {
		return registry.Found{}, registry.ErrUnavailable
	}

	if pulled, err := b.tryPrebuilt(t.Context()); err != nil || pulled {
		t.Fatalf("result=%v error=%v", pulled, err)
	}
}

// --no-prebuilt reaches no registry: nothing is resolved and the build carries on.
func TestTryPrebuiltSkippedByNoPrebuilt(t *testing.T) {
	b := prebuiltObject(t, []byte("echo demo\n"), "origin.invalid/lab")

	oldResolve := resolvePrebuilt
	t.Cleanup(func() { resolvePrebuilt = oldResolve })
	resolvePrebuilt = func(context.Context, string, string, registry.Address) (registry.Found, error) {
		t.Error("a registry was consulted under --no-prebuilt")
		return registry.Found{}, registry.ErrNotFound
	}
	prev := config.Global.SkipPrebuilt
	config.Global.SkipPrebuilt = true
	t.Cleanup(func() { config.Global.SkipPrebuilt = prev })

	got, err := b.tryPrebuilt(t.Context())
	if err != nil || got != prebuiltResult(false) {
		t.Fatalf("result=%v err=%v, want a local build", got, err)
	}
}

// annotationsFor is what a registry serves for an artifact built with equiv.
func annotationsFor(equiv meta.KeyRef) map[string]string {
	return map[string]string{
		registry.AnnTitle:       "demo/1",
		registry.AnnSchema:      strconv.Itoa(meta.SchemaVersion),
		registry.AnnArch:        registry.ArchNoarch,
		registry.AnnEquivScheme: equiv.Scheme,
		registry.AnnEquivSHA:    equiv.SHA256,
	}
}

func TestPlanPrebuiltDecides(t *testing.T) {
	oldResolve := resolvePrebuilt
	t.Cleanup(func() { resolvePrebuilt = oldResolve })

	tests := []struct {
		name      string
		published func(want meta.KeyRef) meta.KeyRef
		known     bool
		want      prebuiltChoice
	}{
		{"matching artifact is pulled", func(w meta.KeyRef) meta.KeyRef { return w }, true, prebuiltPull},
		{"other recipe is built", func(meta.KeyRef) meta.KeyRef { return meta.KeyRef{Scheme: "script-equiv-v1", SHA256: "other"} }, true, prebuiltNone},
		{"pending dependency stays undecided", func(w meta.KeyRef) meta.KeyRef { return w }, false, prebuiltUndecided},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := prebuiltObject(t, []byte("echo demo\n"), "origin.invalid/lab")
			want, err := b.prebuiltEquivalence(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			resolvePrebuilt = func(context.Context, string, string, registry.Address) (registry.Found, error) {
				return registry.Found{Annotations: annotationsFor(tt.published(want))}, nil
			}
			if err := b.planPrebuilt(t.Context(), tt.known); err != nil {
				t.Fatal(err)
			}
			if b.prebuilt.choice != tt.want {
				t.Fatalf("choice = %v, want %v", b.prebuilt.choice, tt.want)
			}
		})
	}
}

// A planned node reaches the registry for its pull and no further: the
// candidate was found when planning ran, and a build plan skips the lookup.
func TestTryPrebuiltFollowsThePlan(t *testing.T) {
	b := prebuiltObject(t, []byte("echo demo\n"), "origin.invalid/lab")
	want, err := b.prebuiltEquivalence(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	oldResolve, oldPull := resolvePrebuilt, pullPrebuilt
	t.Cleanup(func() { resolvePrebuilt, pullPrebuilt = oldResolve, oldPull })
	resolves := 0
	resolvePrebuilt = func(context.Context, string, string, registry.Address) (registry.Found, error) {
		resolves++
		return registry.Found{Annotations: annotationsFor(want)}, nil
	}
	pulls := 0
	pullPrebuilt = func(_ context.Context, _, _ string, _ ocispec.Descriptor, _ map[string]string, dest string) error {
		pulls++
		return os.WriteFile(dest, nil, 0o644)
	}

	if err := b.planPrebuilt(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if got, err := b.tryPrebuilt(t.Context()); err != nil || got != prebuiltResult(true) || resolves != 1 || pulls != 1 {
		t.Fatalf("planned pull: result=%v err=%v resolves=%d pulls=%d", got, err, resolves, pulls)
	}

	b.prebuilt = prebuiltPlan{choice: prebuiltNone}
	if got, err := b.tryPrebuilt(t.Context()); err != nil || got || resolves != 1 || pulls != 1 {
		t.Fatalf("planned build: result=%v err=%v resolves=%d pulls=%d", got, err, resolves, pulls)
	}
}

func planNode(name string, typ artifact.Type, choice prebuiltChoice, deps ...string) *BuildObject {
	return &BuildObject{
		spec:     Spec{Image: ImageSpec{Name: name, Type: typ}, Dependencies: deps},
		prebuilt: prebuiltPlan{choice: choice},
	}
}

func TestDependencyPlan(t *testing.T) {
	key := meta.KeyRef{Scheme: "script-equiv-v1", SHA256: "abc"}
	keyed := planNode("data/1", artifact.TypeData, prebuiltUndecided)
	keyed.plannedEquiv = key
	bg := &BuildGraph{graph: map[string]*BuildObject{
		"data/1": keyed,
		"data/2": planNode("data/2", artifact.TypeData, prebuiltUndecided), // equivalence not derived yet
		"tool/1": planNode("tool/1", artifact.TypeApp, prebuiltUndecided),
	}}

	planned, ok := bg.dependencyPlan(planNode("top/1", artifact.TypeData, prebuiltUndecided, "data/1", "tool/1"))
	if !ok || planned["data/1"].Equiv != key || planned["tool/1"].Type != artifact.TypeApp {
		t.Errorf("planned = %+v, ok = %v", planned, ok)
	}
	if _, ok := bg.dependencyPlan(planNode("top/1", artifact.TypeData, prebuiltUndecided, "data/2")); ok {
		t.Error("a data dependency with no derived equivalence counted as known")
	}
	if _, ok := bg.dependencyPlan(planNode("top/1", artifact.TypeData, prebuiltUndecided, "elsewhere/1")); ok {
		t.Error("a dependency neither installed nor planned counted as known")
	}
}

func TestPruneDependencies(t *testing.T) {
	build := func(topChoice prebuiltChoice) (*BuildGraph, []*BuildObject, *BuildObject) {
		tool := planNode("tool/1", artifact.TypeApp, prebuiltUndecided)
		data := planNode("data/1", artifact.TypeData, prebuiltUndecided)
		top := planNode("top/1", artifact.TypeData, topChoice, "tool/1", "data/1")
		graph := map[string]*BuildObject{"tool/1": tool, "data/1": data, "top/1": top}
		return &BuildGraph{graph: graph}, []*BuildObject{tool, data, top}, top
	}

	bg, order, top := build(prebuiltPull)
	if kept := bg.pruneDependencies(order, []string{"top/1"}); len(kept) != 1 || kept[0] != top ||
		len(top.prunedDeps) != 2 || !order[0].pruned || top.pruned {
		t.Errorf("a pulled root kept %d nodes, pruned %v", len(kept), top.prunedDeps)
	}

	bg, order, top = build(prebuiltNone)
	if kept := bg.pruneDependencies(order, []string{"top/1"}); len(kept) != 3 || len(top.prunedDeps) != 0 {
		t.Errorf("a built root kept %d nodes, pruned %v", len(kept), top.prunedDeps)
	}

	// A dependency another root asked for stays, and is not reported as left out.
	bg, order, top = build(prebuiltPull)
	if kept := bg.pruneDependencies(order, []string{"top/1", "tool/1"}); len(kept) != 2 ||
		len(top.prunedDeps) != 1 || top.prunedDeps[0] != "data/1" {
		t.Errorf("kept %d nodes, pruned %v", len(kept), top.prunedDeps)
	}
}

// A dependency not installed yet enters the equivalence by its planned key.
func TestPlannedDependencyEntersEquivalence(t *testing.T) {
	keyOf := func(sha string) meta.KeyRef {
		b := prebuiltObject(t, []byte("echo demo\n"), "origin.invalid/lab")
		b.spec.Image.Type = artifact.TypeData
		b.spec.Dependencies = []string{"data/1"}
		b.plannedDeps = map[string]plannedDep{
			"data/1": {Name: "data/1", Type: artifact.TypeData, Equiv: meta.KeyRef{Scheme: "script-equiv-v1", SHA256: sha}},
		}
		got, err := b.prebuiltEquivalence(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	first, second := keyOf(strings.Repeat("a", 64)), keyOf(strings.Repeat("a", 64))
	if first != second {
		t.Error("the same planned dependency gave two keys")
	}
	if first == keyOf(strings.Repeat("b", 64)) {
		t.Error("a different planned dependency key gave the same equivalence")
	}
}

// A step says where its published copy was looked for, and whether the
// registry could not be reached, which a copy that is simply absent is not.
func TestPlannedStepSaysWhereAndHowTheLookupEnded(t *testing.T) {
	oldResolve := resolvePrebuilt
	t.Cleanup(func() { resolvePrebuilt = oldResolve })

	b := prebuiltObject(t, []byte("echo demo\n"), "origin.invalid/lab")
	for _, tc := range []struct {
		err         error
		unreachable bool
	}{
		{registry.ErrNotFound, false},
		{registry.ErrUnavailable, true},
	} {
		resolvePrebuilt = func(context.Context, string, string, registry.Address) (registry.Found, error) {
			return registry.Found{}, tc.err
		}
		if err := b.planPrebuilt(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		step := b.PlannedStep(t.Context())
		if step.Registry != "origin.invalid/lab" || step.NoRegistry != "" || step.Unreachable != tc.unreachable || step.Equiv.Empty() {
			t.Errorf("%v: step = %+v", tc.err, step)
		}
	}

	b.buildType = BuildTypeConda
	if step := b.PlannedStep(t.Context()); step.Registry != "" || step.NoRegistry == "" {
		t.Errorf("a Conda build was looked up: %+v", step)
	}
}
