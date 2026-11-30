package build

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
)

// withInstalledBase installs a base image and points every image search at it.
// Its bytes are never read: the callers under test resolve a path.
func withInstalledBase(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "images")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "ubuntu24--base.sqf")
	if err := os.WriteFile(base, []byte("SQF"), 0o644); err != nil {
		t.Fatal(err)
	}

	prevPaths := config.GlobalDataPaths
	config.GlobalDataPaths.ImagesDirs = []string{dir}
	settingstest.Override(t, "default_distro", "ubuntu24")
	t.Cleanup(func() { config.GlobalDataPaths = prevPaths })
	return base
}

// A definition bootstraps its own root from the definition itself, so a plan of
// only definitions — the base's own build among them — resolves no base. This
// is what lets the base be built when none exists yet.
func TestGraphSkipsBaseForDefinitionOnlyPlans(t *testing.T) {
	// No base configured and none installed, so any resolution attempt fails.
	settingstest.Override(t, "default_distro", "")

	def := &BuildObject{spec: Spec{Image: ImageSpec{Name: "ubuntu24/base"}}, buildType: BuildTypeDef}
	bg := &BuildGraph{graph: map[string]*BuildObject{def.NameVersion(): def}}

	if err := bg.resolveBase(t.Context()); err != nil {
		t.Fatalf("a definition-only plan tried to resolve a base: %v", err)
	}
	if def.spec.Base != "" {
		t.Errorf("Base = %q, want empty — a definition has no base to run inside", def.spec.Base)
	}
}

// Script and Conda builds run their install and their packing inside the base,
// so the graph records it on them before any node runs.
func TestGraphRecordsBaseOnDependents(t *testing.T) {
	base := withInstalledBase(t)

	script := &BuildObject{spec: Spec{Image: ImageSpec{Name: "samtools/1.23.1"}}, buildType: BuildTypeScript}
	conda := &BuildObject{spec: Spec{Image: ImageSpec{Name: "numpy/2.1.0"}}, buildType: BuildTypeConda}
	bg := &BuildGraph{
		update: true, // treat both as missing without touching the installed set
		graph: map[string]*BuildObject{
			script.NameVersion(): script,
			conda.NameVersion():  conda,
		},
	}

	if err := bg.resolveBase(t.Context()); err != nil {
		t.Fatalf("resolveBase: %v", err)
	}
	for _, obj := range []*BuildObject{script, conda} {
		if obj.spec.Base != base {
			t.Errorf("%s Base = %q, want %q", obj.NameVersion(), obj.spec.Base, base)
		}
	}
}

// A base already chosen for the build is kept: the graph resolves once, and a
// backend re-checking must not pick a different root mid-build.
func TestResolveBaseKeepsAnAlreadyChosenBase(t *testing.T) {
	withInstalledBase(t)

	b := &BuildObject{spec: Spec{Image: ImageSpec{Name: "samtools/1.23.1"}}, buildType: BuildTypeScript}
	b.spec.Base = "/somewhere/else.sif"

	if err := b.resolveBase(t.Context()); err != nil {
		t.Fatalf("resolveBase: %v", err)
	}
	if b.spec.Base != "/somewhere/else.sif" {
		t.Errorf("Base = %q, want the one already chosen", b.spec.Base)
	}
}

// A root no source offers is refused by name. Built by name it would fall back to
// Conda, which runs inside the root it is building, and resolve the root again forever.
func TestResolveBaseRefusesARootNoSourceOffers(t *testing.T) {
	prevPaths := config.GlobalDataPaths
	config.GlobalDataPaths.ImagesDirs = []string{t.TempDir()}
	t.Cleanup(func() { config.GlobalDataPaths = prevPaths })
	settingstest.Override(t, "default_distro", "ubuntu24")
	setTestSource(t, writeRecipe(t, "samtools/1.23.1", "#DESC:SAMtools\necho build\n"))

	_, err := ResolveBase(t.Context())
	if !errors.Is(err, ErrNoRootRecipe) || !strings.Contains(err.Error(), "ubuntu24/base") {
		t.Fatalf("err = %v, want ErrNoRootRecipe naming ubuntu24/base", err)
	}
}

// A root whose recipe is a script would run inside the root it builds, so it is refused too.
func TestResolveBaseRefusesARootThatIsNotADefinition(t *testing.T) {
	prevPaths := config.GlobalDataPaths
	config.GlobalDataPaths.ImagesDirs = []string{t.TempDir()}
	t.Cleanup(func() { config.GlobalDataPaths = prevPaths })
	settingstest.Override(t, "default_distro", "ubuntu24")
	setTestSource(t, writeRecipe(t, "ubuntu24/base", "#DESC:not a definition\necho build\n"))

	_, err := ResolveBase(t.Context())
	if !errors.Is(err, ErrNoRootRecipe) || !strings.Contains(err.Error(), "not a definition") {
		t.Fatalf("err = %v, want ErrNoRootRecipe saying the recipe is not a definition", err)
	}
}
