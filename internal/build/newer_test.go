package build

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/lifecycle"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/testenv"
)

// asRelease sets the running client's release for one test.
func asRelease(t *testing.T, version string) {
	t.Helper()
	old := lifecycle.Client
	lifecycle.Client = version
	t.Cleanup(func() { lifecycle.Client = old })
}

// A #DEP: takes the version this client can use, and is refused rather than sent to conda when none is.
func TestADepOnANewerRecipe(t *testing.T) {
	asRelease(t, "1.0.0")
	root := writeRecipe(t, "tool/1.0", "#DEP: samtools\n")
	newer := testenv.Recipe("samtools/9.9", "#MIN_VERSION: 99.0\n")
	if err := os.MkdirAll(filepath.Join(root, "recipes", "samtools"), 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "recipes", "samtools", "9.9"), []byte(newer), 0o664); err != nil {
		t.Fatal(err)
	}
	open := func() catalog.Catalog {
		cat, err := catalog.Open(t.Context(), []catalog.Spec{{Name: "test", Base: root}}, catalog.Cache{})
		if err != nil {
			t.Fatal(err)
		}
		return cat
	}

	if _, err := resolveDeps(t.Context(), open(), []string{"tool/1.0"}, nil); !errors.Is(err, notation.ErrNewer) {
		t.Errorf("resolveDeps = %v, want the release samtools/9.9 needs", err)
	}
	installed := module.HaveFrom(map[string]bool{"samtools/9.9": true})
	if _, err := resolveDeps(t.Context(), open(), []string{"tool/1.0"}, installed); err != nil {
		t.Errorf("resolveDeps = %v, want the installed samtools/9.9 used without its recipe", err)
	}

	old := filepath.Join(root, "recipes", "samtools", "1.0")
	if err := os.WriteFile(old, []byte(testenv.Recipe("samtools/1.0", "")), 0o664); err != nil {
		t.Fatal(err)
	}
	plan, err := resolveDeps(t.Context(), open(), []string{"tool/1.0"}, nil)
	if err != nil || len(plan.Order) != 2 || plan.Order[0].Name() != "samtools/1.0" {
		t.Errorf("plan = %+v, %v; want samtools/1.0 below tool/1.0", plan, err)
	}
}

// A channel:: name is conda's: a recipe of the same name neither refuses it nor gives it dependencies.
func TestAChannelNameIgnoresRecipes(t *testing.T) {
	asRelease(t, "1.0.0")
	setTestSource(t, writeRecipe(t, "bcftools-template", "#MIN_VERSION: 99.0\n#TARGET: bcftools/{{version}}\n#PH: version:1.20\n"))
	dir := t.TempDir()
	obj, err := NewBuildObject(t.Context(), "bioconda::bcftools/1.20", false, dir, false)
	if err != nil {
		t.Fatalf("NewBuildObject: %v", err)
	}
	graph, err := NewBuildGraph(PlanOnly(t.Context()), []*BuildObject{obj}, dir, false, false)
	if err != nil {
		t.Fatalf("NewBuildGraph: %v", err)
	}
	if obj.BuildType() != BuildTypeConda || len(graph.order) != 1 || graph.order[0] != obj {
		t.Errorf("type = %v, order = %v", obj.BuildType(), graph.order)
	}
}

// A build file for a newer client is refused when the build object is made, before anything is planned or submitted.
func TestABuildFileForANewerClientIsRefused(t *testing.T) {
	asRelease(t, "1.0.0")
	dir := t.TempDir()
	script := filepath.Join(dir, "demo.sh")
	if err := os.WriteFile(script, []byte(testenv.Recipe("demo.sh", "#MIN_VERSION: 99.0\n")), 0o664); err != nil {
		t.Fatal(err)
	}
	if _, err := FromExternalSource(t.Context(), filepath.Join(dir, "demo"), script, false, dir, false); !errors.Is(err, notation.ErrNewer) {
		t.Errorf("FromExternalSource = %v, want the release it needs", err)
	}
}
