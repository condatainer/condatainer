package build

import (
	"context"
	"errors"
	"github.com/condatainer/condatainer/internal/artifact"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/testenv"
)

// depSource writes a collection with a small dependency graph:
//
//	app/1.0 -> lib/2.0 -> base-tool/1.0
//	other/1.0 -> lib/2.0            (a diamond)
//	app/1.0 -> samtools/1 min=1.10      (no recipe: conda lists it)
func depSource(t *testing.T) catalog.Catalog {
	t.Helper()
	listConda(t, map[string][]string{"samtools": {"1.23.1", "1.22", "1.9"}})
	root := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(root, "recipes", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(testenv.Recipe(rel, body)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("app/1.0", "#DESC:app\n#DEP:lib/2.0\n#DEP:samtools/1 min=1.10\n")
	write("other/1.0", "#DESC:other\n#DEP:lib/2.0\n")
	write("lib/2.0", "#DESC:lib\n#DEP:base-tool/1.0\n")
	write("lib/1.0", "#DESC:old lib\n")
	write("base-tool/1.0", "#DESC:base tool\n")

	cat, err := catalog.Open(t.Context(), []catalog.Spec{{Name: "local", Base: root}}, catalog.Cache{})
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

// listConda makes conda's channels list versions for each package, and nothing else, for one test. It returns how many listings were made.
func listConda(t *testing.T, versions map[string][]string) *int {
	t.Helper()
	calls := new(int)
	old := conda.Versions
	conda.Versions = func(_ context.Context, name string) ([]string, error) {
		*calls++
		if v, ok := versions[name]; ok {
			return v, nil
		}
		return nil, conda.ErrNoPackage
	}
	t.Cleanup(func() { conda.Versions = old })
	return calls
}

func names(nodes []depNode) []string {
	out := make([]string, len(nodes))
	for i, n := range nodes {
		out[i] = n.Name()
	}
	return out
}

func TestResolveOrder(t *testing.T) {
	cat := depSource(t)
	plan, err := resolveDeps(t.Context(), cat, []string{"app/1.0"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	got := names(plan.Order)
	want := []string{"base-tool/1.0", "lib/2.0", "samtools/1.23.1", "app/1.0"}
	if !slices.Equal(got, want) {
		t.Fatalf("Order = %v, want %v (dependencies first)", got, want)
	}
	// Nothing is installed, so everything is missing.
	if len(plan.Missing) != len(plan.Order) {
		t.Errorf("Missing = %v, want all of Order", names(plan.Missing))
	}
}

// A tool no source provides is a node with a nil Entry, named after the release conda lists.
func TestResolveNotProvided(t *testing.T) {
	cat := depSource(t)
	plan, err := resolveDeps(t.Context(), cat, []string{"app/1.0"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	var conda *depNode
	for i, n := range plan.Order {
		if n.Dep.Name == "samtools" {
			conda = &plan.Order[i]
		}
	}
	if conda == nil {
		t.Fatal("the unprovided dep was dropped from the plan")
	}
	if conda.Entry != nil || conda.Source != nil {
		t.Errorf("unprovided node carries an entry: %+v", conda)
	}
	if conda.Dep.Version != "1.23.1" || conda.Dep.Min != "1.10" {
		t.Errorf("dep = %+v, want the version as written, which conda lists, and its floor", conda.Dep)
	}
}

func TestResolveDiamond(t *testing.T) {
	cat := depSource(t)
	plan, err := resolveDeps(t.Context(), cat, []string{"app/1.0", "other/1.0"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	got := names(plan.Order)
	if n := slices.Index(got, "lib/2.0"); n < 0 {
		t.Fatalf("Order = %v", got)
	}
	if c := strings.Count(strings.Join(got, " "), "lib/2.0"); c != 1 {
		t.Errorf("lib/2.0 appears %d times, want deduplicated", c)
	}
	// Every dependency still precedes its dependents.
	for _, pair := range [][2]string{
		{"base-tool/1.0", "lib/2.0"}, {"lib/2.0", "app/1.0"}, {"lib/2.0", "other/1.0"},
	} {
		if slices.Index(got, pair[0]) > slices.Index(got, pair[1]) {
			t.Errorf("%s must come before %s in %v", pair[0], pair[1], got)
		}
	}
}

func TestResolveCycle(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(root, "recipes", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(testenv.Recipe(rel, body)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a/1.0", "#DEP:b/1.0\n")
	write("b/1.0", "#DEP:a/1.0\n")

	cat, err := catalog.Open(t.Context(), []catalog.Spec{{Name: "local", Base: root}}, catalog.Cache{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolveDeps(t.Context(), cat, []string{"a/1.0"}, nil); err == nil ||
		!strings.Contains(err.Error(), "cycle") {
		t.Errorf("err = %v, want a cycle report", err)
	}
}

// Installed satisfies a dep and stops the walk: what is already there needs no
// dependencies rebuilt beneath it.
func TestResolveHave(t *testing.T) {
	cat := depSource(t)
	have := func(name string) []string {
		if name == "lib" {
			return []string{"1.0", "2.0"}
		}
		return nil
	}
	plan, err := resolveDeps(t.Context(), cat, []string{"app/1.0"}, have)
	if err != nil {
		t.Fatal(err)
	}

	var lib *depNode
	for i, n := range plan.Order {
		if n.Dep.Name == "lib" {
			lib = &plan.Order[i]
		}
	}
	if lib == nil || lib.Installed != "2.0" {
		t.Fatalf("lib node = %+v, want Installed 2.0", lib)
	}
	if slices.Contains(names(plan.Order), "base-tool/1.0") {
		t.Error("an installed dep should not pull its own dependencies")
	}
	if slices.Contains(names(plan.Missing), "lib/2.0") {
		t.Error("an installed dep should not be Missing")
	}
}

// With no preferred version, the newest in range wins — installed first.
func TestResolveNewestInRange(t *testing.T) {
	cat := depSource(t)

	plan, err := resolveDeps(t.Context(), cat, []string{"lib"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(plan.Order); !slices.Contains(got, "lib/2.0") {
		t.Errorf("Order = %v, want the newest available", got)
	}

	// An older installed copy is preferred over a newer available one, so a
	// bare dep does not rebuild whenever upstream moves.
	have := func(name string) []string {
		if name == "lib" {
			return []string{"1.0"}
		}
		return nil
	}
	plan, err = resolveDeps(t.Context(), cat, []string{"lib"}, have)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Order[0].Installed != "1.0" || len(plan.Missing) != 0 {
		t.Errorf("node = %+v, missing = %v, want the installed 1.0 reused",
			plan.Order[0], names(plan.Missing))
	}
}

// min= and max= bound both ends of what an installed release may be.
func TestResolveConstraintBounds(t *testing.T) {
	cat := depSource(t)
	have := func(string) []string { return []string{"1.09", "1.30"} }

	plan, err := resolveDeps(t.Context(), cat, []string{"samtools/1 min=1.10 max=1.23"}, have)
	if err != nil {
		t.Fatal(err)
	}
	// 1.30 is above max= and 1.09 below min=, so neither satisfies and the
	// node stays unprovided.
	if plan.Order[0].Installed != "" {
		t.Errorf("Installed = %q, want neither candidate accepted", plan.Order[0].Installed)
	}
}

// A template dep is substituted from the parent's expansion before it has a
// name at all.
func TestResolveTemplateDep(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(root, "recipes", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(testenv.Recipe(rel, body)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("grch38/gtf-gencode", "#TARGET:grch38/gtf/{{gencode_version}}\n#PH: gencode_version values=47..49\n")
	write("grch38/star-gencode",
		"#TARGET:grch38/star/{{star_version}}/gencode{{gencode_version}}\n"+
			"#PH: star_version values=2.7.11b\n#PH: gencode_version values=47..49\n"+
			"#DEP:grch38/gtf/{{gencode_version}}\n")

	cat, err := catalog.Open(t.Context(), []catalog.Spec{{Name: "local", Base: root}}, catalog.Cache{})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := resolveDeps(t.Context(), cat, []string{"grch38/star/2.7.11b/gencode48"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := names(plan.Order)
	if !slices.Contains(got, "grch38/gtf/48") {
		t.Errorf("Order = %v, want the dep substituted with the parent's 48", got)
	}
	if slices.Index(got, "grch38/gtf/48") != 0 {
		t.Errorf("Order = %v, want the dep first", got)
	}
}

// A recipe that does not build on this machine stops the plan before anything
// builds, naming what needed it. An installed copy needs no build.
func TestResolveRefusesARecipeThatDoesNotBuildHere(t *testing.T) {
	other := "amd64"
	if runtime.GOARCH == "amd64" {
		other = "arm64"
	}
	root := t.TempDir()
	for rel, body := range map[string]string{
		"app/1.0":  "#DESC:app\n#DEP:tool/1.0\n",
		"tool/1.0": "#DESC:tool\n#INPUT: bin arch=" + other + " url=https://example.invalid/bin\n",
	} {
		p := filepath.Join(root, "recipes", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(testenv.Recipe(rel, body)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cat, err := catalog.Open(t.Context(), []catalog.Spec{{Name: "local", Base: root}}, catalog.Cache{})
	if err != nil {
		t.Fatal(err)
	}

	_, err = resolveDeps(t.Context(), cat, []string{"app/1.0"}, nil)
	if !errors.Is(err, recipe.ErrUnsupportedArch) || !strings.Contains(err.Error(), "needed by app/1.0") {
		t.Fatalf("err = %v, want recipe.ErrUnsupportedArch naming app/1.0", err)
	}

	installed := func(name string) []string {
		if name == "tool" {
			return []string{"1.0"}
		}
		return nil
	}
	if _, err := resolveDeps(t.Context(), cat, []string{"app/1.0"}, installed); err != nil {
		t.Errorf("an installed tool was refused: %v", err)
	}
}

// dirCatalog opens a catalog of one directory source holding recipes.
func dirCatalog(t *testing.T, recipes map[string]string) catalog.Catalog {
	t.Helper()
	root := t.TempDir()
	for rel, body := range recipes {
		p := filepath.Join(root, "recipes", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(testenv.Recipe(rel, body)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cat, err := catalog.Open(t.Context(), []catalog.Spec{{Name: "local", Base: root}}, catalog.Cache{})
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

// A dependency whose recipe is skipped stops the plan with the recipe's error, and is not handed to the conda fallback.
func TestResolveStopsAtASkippedDependency(t *testing.T) {
	cat := dirCatalog(t, map[string]string{
		"grch38/index/gencode":  "#TYPE:data\n#DEP:grch38/genome/gencode\n",
		"grch38/genome/gencode": "#TYPE:data\n#DEP: star colour=red\n",
	})
	_, err := resolveDeps(t.Context(), cat, []string{"grch38/index/gencode"}, nil)
	if !errors.Is(err, catalog.ErrSkippedRecipe) || !strings.Contains(err.Error(), "grch38/genome/gencode") || !strings.Contains(err.Error(), "needed by grch38/index/gencode") {
		t.Errorf("err = %v, want ErrSkippedRecipe naming the dependency and what needs it", err)
	}
}

// min= and max= bound a version, so on a #DEP: that names a data overlay they are refused, naming the line and the recipe, even when the label reads as a version.
func TestResolveRefusesARangeOnData(t *testing.T) {
	cat := dirCatalog(t, map[string]string{
		"grch38/index/gencode":     "#TYPE:data\n#DEP:grch38/genome/gencode/47 max=47.1\n",
		"grch38/genome/gencode/47": "#TYPE:data\n",
	})
	_, err := resolveDeps(t.Context(), cat, []string{"grch38/index/gencode"}, nil)
	if !errors.Is(err, ErrDataRange) || !strings.Contains(err.Error(), "grch38/genome/gencode/47 max=47.1") || !strings.Contains(err.Error(), "grch38/index/gencode") {
		t.Errorf("err = %v, want ErrDataRange naming the #DEP: and the recipe", err)
	}
}

// familySource is a recipe whose #DEP: names a family and a floor, and no recipe for the tool.
func familySource(t *testing.T, dep string) catalog.Catalog {
	t.Helper()
	root := t.TempDir()
	p := filepath.Join(root, "recipes", "idx", "1.0")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(testenv.Recipe("idx/1.0", "#DESC:index\n#DEP:"+dep+"\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Open(t.Context(), []catalog.Spec{{Name: "local", Base: root}}, catalog.Cache{})
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

// A #DEP: no recipe answers resolves to one release: installed in range first, else the release conda lists for it.
func TestResolveDepToARelease(t *testing.T) {
	listed := []string{"1.9", "1.24.0", "1.23.1.1", "1.23.1", "2.0"}
	for _, tc := range []struct {
		name, dep string
		have      []string
		want      string
	}{
		{"a family takes the newest in range", "samtools/1 min=1.10", nil, "samtools/1.24.0"},
		{"a bare name takes the newest above its floor", "samtools min=1.10", nil, "samtools/2.0"},
		{"an installed release in range is reused", "samtools/1 min=1.10", []string{"1.22", "2.1"}, "samtools/1.22"},
		{"the version as written wins when listed", "samtools/1.23.1", nil, "samtools/1.23.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listConda(t, map[string][]string{"samtools": listed})
			have := func(name string) []string {
				if name == "samtools" {
					return tc.have
				}
				return nil
			}
			plan, err := resolveDeps(t.Context(), familySource(t, tc.dep), []string{"idx/1.0"}, have)
			if err != nil {
				t.Fatal(err)
			}
			dep, _ := module.ParseDep(tc.dep)
			if got := plan.Resolved[dep.String()]; got != tc.want {
				t.Errorf("Resolved[%s] = %q, want %q (order %v)", dep, got, tc.want, names(plan.Order))
			}
			if !slices.Contains(names(plan.Order), tc.want) {
				t.Errorf("Order = %v, want %s in it", names(plan.Order), tc.want)
			}
		})
	}
}

// A #DEP: with nothing in range, or whose listing fails, is refused at plan time, naming it.
func TestResolveDepWithNoRelease(t *testing.T) {
	for dep, want := range map[string]error{
		"samtools/1.30":        conda.ErrNoRelease,
		"bowtie2/2 min=2.5":    ErrNoPackage,
		"samtools/1 min=1.100": conda.ErrNoRelease,
		"fermi2":               conda.ErrNoRelease,
	} {
		listConda(t, map[string][]string{"samtools": {"1.9", "1.24.0"}, "fermi2": {"r170", "r204"}})
		_, err := resolveDeps(t.Context(), familySource(t, dep), []string{"idx/1.0"}, nil)
		if !errors.Is(err, want) || !strings.Contains(err.Error(), "#DEP: "+dep+": "+want.Error()) || !strings.Contains(err.Error(), "needed by idx/1.0") {
			t.Errorf("%s: err = %v, want %q after the declaration, needed by idx/1.0", dep, err, want)
		}
	}
}

// A root was resolved from what a person typed, so only the #DEP: is listed.
func TestResolveListsCondaForADepOnly(t *testing.T) {
	calls := listConda(t, map[string][]string{"samtools": {"1.24.0"}})
	cat := familySource(t, "samtools/1")
	if _, err := resolveDeps(t.Context(), cat, []string{"samtools/1.24.0", "idx/1.0"}, nil); err != nil {
		t.Fatal(err)
	}
	if *calls != 1 {
		t.Errorf("conda was listed %d times, want once, for the #DEP:", *calls)
	}
}

// A dependency with a range that nothing installed satisfies names the release a recipe's #DEP: would: here the release conda lists for it.
func TestReleaseForNamesTheNewestInRange(t *testing.T) {
	listConda(t, map[string][]string{"samtools": {"1.9", "1.22", "1.24.0", "2.0"}})
	got, err := ReleaseFor(t.Context(), familySource(t, "samtools/1 min=1.10"), "", module.Dep{Name: "samtools", Version: "1", Min: "1.10", Max: "1.23"})
	if err != nil || got != "samtools/1.22" {
		t.Errorf("ReleaseFor = %q, %v; want samtools/1.22", got, err)
	}
}

// rTemplate is a collection with one template recipe, ubuntu24/r/{{version}}, offering 4.5.2 and 4.3.3.
func rTemplate(t *testing.T) catalog.Catalog {
	t.Helper()
	root := t.TempDir()
	p := filepath.Join(root, "recipes", "ubuntu24", "r-template.def")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("#DESC: R {{version}}\n#TARGET: ubuntu24/r/{{version}}\n#PH: version values=4.5.2,4.3.3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Open(t.Context(), []catalog.Spec{{Name: "local", Base: root}}, catalog.Cache{})
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

// A bare ranged name is answered by a recipe under the distro before conda is asked.
func TestReleaseForReachesARecipeUnderTheDistro(t *testing.T) {
	calls := listConda(t, map[string][]string{"r": {"4.3.2", "4.5.0"}})
	got, err := ReleaseFor(t.Context(), rTemplate(t), "ubuntu24", module.Dep{Name: "r", Max: "4.3"})
	if err != nil || got != "ubuntu24/r/4.3.3" || *calls != 0 {
		t.Errorf("ReleaseFor = %q, %v, conda listed %d times; want ubuntu24/r/4.3.3 and no listing", got, err, *calls)
	}
}

// A name with a slash is no conda package. Nothing in its range is a miss, and a template's key is never the release.
func TestReleaseForANameWithASlash(t *testing.T) {
	calls := listConda(t, map[string][]string{"r": {"4.5.0"}})
	cat := rTemplate(t)
	for _, tc := range []struct {
		dep  module.Dep
		want string
		err  error
	}{
		{module.Dep{Name: "ubuntu24/r", Max: "4.0"}, "", conda.ErrNoRelease},
		{module.Dep{Name: "ubuntu24/r", Version: "4", Max: "4.0"}, "", conda.ErrNoRelease},
		{module.Dep{Name: "ubuntu24/r", Version: "4.3"}, "ubuntu24/r/4.3.3", nil},
		{module.Dep{Name: "grch38/genome/gencode", Version: "47"}, "grch38/genome/gencode/47", nil},
	} {
		got, err := ReleaseFor(t.Context(), cat, "ubuntu24", tc.dep)
		if got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("ReleaseFor(%s) = %q, %v; want %q, %v", tc.dep, got, err, tc.want, tc.err)
		}
	}
	if *calls != 0 {
		t.Errorf("conda was listed %d times for names with a slash", *calls)
	}
}

// A dependency with type= is built from a recipe of that type. Conda answers type=app alone, for a name no recipe offers.
func TestReleaseForByType(t *testing.T) {
	listConda(t, map[string][]string{"r": {"4.5.0"}, "samtools": {"1.22"}})
	cat := familySource(t, "samtools/1.22")
	for _, tc := range []struct {
		name string
		dep  module.Dep
		want string
	}{
		{"a recipe of the type", module.Dep{Name: "idx", Type: artifact.TypeApp}, "idx/1.0"},
		{"a recipe of another type", module.Dep{Name: "idx", Type: artifact.TypeData}, ""},
		{"conda for an app", module.Dep{Name: "samtools", Type: artifact.TypeApp}, "samtools/1.22"},
		{"conda for nothing else", module.Dep{Name: "samtools", Type: artifact.TypeOS}, ""},
	} {
		got, err := ReleaseFor(t.Context(), cat, "", tc.dep)
		if got != tc.want || tc.want == "" && (err == nil || !strings.Contains(err.Error(), "no recipe offers it as type=")) {
			t.Errorf("%s: %q, %v, want %q", tc.name, got, err, tc.want)
		}
	}
}
