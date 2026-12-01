package catalog

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/module"
)

// solveSource writes a distro-qualified template (two versions) and a bare
// app (two versions) — enough to exercise every SolveName attempt.
func solveSource(t *testing.T) Catalog {
	t.Helper()
	root := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("recipes/ubuntu24/rstudio-server.def",
		"#DESC:RStudio Server {version}\n#TARGET:ubuntu24/rstudio-server/{version}\n#PH: version values=2025.05.0-160,2026.09.0-174\n")
	write("recipes/ubuntu24/xfce4.def", "#DESC:XFCE4\n")
	write("recipes/openjdk/17.0.15", "#DESC:OpenJDK 17.0.15\n")
	write("recipes/openjdk/17.0.18", "#DESC:OpenJDK 17.0.18\n")
	write("recipes/vendor", "#DESC:Vendor {version}\n#TARGET:vendor/{version}\n#PH: version values=1.0,2.0\n")
	write("recipes/vendor-template", "#DESC:Vendor {version}\n#TARGET:vendor/{version}\n#PH: version values=1.0,2.0\n")
	write("recipes/grch38/gtf-gencode-template", "#DESC:GTF {version}\n#TARGET:grch38/gtf/gencode/{version}\n#PH: version values=45,46\n")
	write("recipes/ubuntu24/tool-template.def", "#DESC:Tool {version}\n#TARGET:ubuntu24/tool/{version}\n#PH: version values=1.0,2.0\n")
	write("recipes/cellranger/9.0.1", "#DESC:cellranger\n")

	cat, err := Open(t.Context(), []Spec{{Name: "local", Base: root}}, Cache{})
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

func TestSolveNameExact(t *testing.T) {
	cat := solveSource(t)

	res, found, err := cat.SolveName(t.Context(), nil, "", "cellranger/9.0.1")
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if res.Name != "cellranger/9.0.1" || res.Entry == nil {
		t.Errorf("res = %+v, want the exact entry", res)
	}
}

// A template's own key is a family: SolveName does not find it, and SolveNameOrFamily returns it as one.
func TestSolveNameOrFamilyReturnsTemplateKey(t *testing.T) {
	cat := solveSource(t)

	for _, raw := range []string{"vendor-template", "tool-template", "grch38/gtf-gencode-template"} {
		if _, found, _ := cat.SolveName(t.Context(), nil, "ubuntu24", raw); found {
			t.Errorf("SolveName(%q) found a family", raw)
		}
	}

	for raw, want := range map[string]string{
		"vendor-template":             "vendor-template",
		"tool-template":               "ubuntu24/tool-template",
		"grch38/gtf-gencode-template": "grch38/gtf-gencode-template",
	} {
		res, found, err := cat.SolveNameOrFamily(t.Context(), nil, "ubuntu24", raw)
		if err != nil || !found || !res.IsFamily() || res.Name != want {
			t.Errorf("SolveNameOrFamily(%q) = %+v found=%v err=%v, want family %s", raw, res, found, err, want)
		}
	}

	// A key that is its target's own name is a module: it takes the newest version.
	res, found, err := cat.SolveNameOrFamily(t.Context(), nil, "ubuntu24", "vendor")
	if err != nil || !found || res.IsFamily() || res.Name != "vendor/2.0" {
		t.Errorf("SolveNameOrFamily(vendor) = %+v found=%v err=%v, want vendor/2.0", res, found, err)
	}

	if _, found, _ := cat.SolveNameOrFamily(t.Context(), nil, "ubuntu24", "no-such-thing"); found {
		t.Error("an unknown name was found")
	}
}

func TestSolveNameBarePicksNewestAvailable(t *testing.T) {
	cat := solveSource(t)

	res, found, err := cat.SolveName(t.Context(), nil, "", "openjdk")
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if res.Name != "openjdk/17.0.18" || res.Installed != "" {
		t.Errorf("res = %+v, want newest openjdk/17.0.18, nothing installed", res)
	}
}

func TestSolveNamePartialVersionFamilyMatch(t *testing.T) {
	cat := solveSource(t)

	res, found, err := cat.SolveName(t.Context(), nil, "", "openjdk/17")
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if res.Name != "openjdk/17.0.18" {
		t.Errorf("res.Name = %q, want openjdk/17.0.18", res.Name)
	}
}

func TestSolveNameInstalledBeatsNewer(t *testing.T) {
	cat := solveSource(t)
	have := func(name string) []string {
		if name == "openjdk" {
			return []string{"17.0.15"}
		}
		return nil
	}

	res, found, err := cat.SolveName(t.Context(), have, "", "openjdk/17")
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if res.Name != "openjdk/17.0.15" || res.Installed != "17.0.15" {
		t.Errorf("res = %+v, want the installed 17.0.15 reused", res)
	}
}

// have answers before the catalog is ever consulted — an installed overlay
// resolves even when the catalog has nothing backing it at all (empty
// source, or the recipe has since moved or dropped), matching the "check
// what's already installed first, no network/catalog call" rule.
func TestSolveNameInstalledResolvesWithEmptyCatalog(t *testing.T) {
	root := t.TempDir()
	cat, err := Open(t.Context(), []Spec{{Name: "empty", Base: root}}, Cache{})
	if err != nil {
		t.Fatal(err)
	}
	have := func(name string) []string {
		if name == "ubuntu24/rstudio-server" {
			return []string{"2026.09.0-174"}
		}
		if name == "openjdk" {
			return []string{"17.0.15"}
		}
		return nil
	}

	res, found, err := cat.SolveName(t.Context(), have, "ubuntu24", "rstudio-server")
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if res.Name != "ubuntu24/rstudio-server/2026.09.0-174" || res.Installed != "2026.09.0-174" {
		t.Errorf("res = %+v, want the installed version with no catalog backing", res)
	}
	if res.Entry != nil {
		t.Errorf("res.Entry = %+v, want nil — nothing in the catalog backs this", res.Entry)
	}

	res, found, err = cat.SolveName(t.Context(), have, "", "openjdk")
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if res.Name != "openjdk/17.0.15" || res.Installed != "17.0.15" {
		t.Errorf("res = %+v, want the installed app version with no catalog backing", res)
	}
}

func TestSolveNameDistroPrefixRetry(t *testing.T) {
	cat := solveSource(t)

	// Bare, no distro prefix, no version: only found once retried under distro.
	if _, found, _ := cat.SolveName(t.Context(), nil, "", "rstudio-server"); found {
		t.Fatal("no distro supplied: should not resolve")
	}

	res, found, err := cat.SolveName(t.Context(), nil, "ubuntu24", "rstudio-server")
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if res.Name != "ubuntu24/rstudio-server/2026.09.0-174" {
		t.Errorf("res.Name = %q, want the newest under the distro prefix", res.Name)
	}
}

func TestSolveNameNoDistroRetryPastOneSlash(t *testing.T) {
	cat := solveSource(t)

	// Already has an internal slash: a distro prefix would add a second, so
	// it must not be tried even when nothing resolves as given.
	_, found, err := cat.SolveName(t.Context(), nil, "ubuntu24", "grch38/genome")
	if err != nil || found {
		t.Errorf("found=%v err=%v, want not found without a distro-prefix retry", found, err)
	}
}

func TestSolveNameNotFound(t *testing.T) {
	cat := solveSource(t)

	for _, raw := range []string{"nothing-here", "openjdk/99", "", "bioconda::star/2.7.11b"} {
		res, found, err := cat.SolveName(t.Context(), nil, "ubuntu24", raw)
		if err != nil || found {
			t.Errorf("SolveName(%q) = %+v, found=%v err=%v, want not found", raw, res, found, err)
		}
	}
}

// A flat, versionless entry directly under a distro — "ubuntu24/xfce4", no
// #PH: axis — must still resolve even though "ubuntu24" is itself a
// registered distro (via this very entry's own os type): the bare-distro
// guard is for a request with no version to satisfy, not for every dep whose
// Name happens to be a distro.
func TestSolveNameFlatKeyUnderRegisteredDistro(t *testing.T) {
	cat := solveSource(t)

	res, found, err := cat.SolveName(t.Context(), nil, "", "ubuntu24/xfce4")
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if res.Name != "ubuntu24/xfce4" {
		t.Errorf("res.Name = %q, want ubuntu24/xfce4", res.Name)
	}

	// And by the bare-name distro-prefix retry, same as any other bare name.
	res, found, err = cat.SolveName(t.Context(), nil, "ubuntu24", "xfce4")
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if res.Name != "ubuntu24/xfce4" {
		t.Errorf("res.Name = %q, want ubuntu24/xfce4", res.Name)
	}
}

// dataSource writes two flat, non-templated data entries sharing a prefix —
// alternative sources for the same reference, never versions of one
// another — enough to exercise every "no autofill for data" case.
func dataSource(t *testing.T) Catalog {
	t.Helper()
	root := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("recipes/grch38/genome/ucsc", "#DESC:UCSC genome\n")
	write("recipes/grch38/genome/ensembl", "#DESC:Ensembl genome\n")

	cat, err := Open(t.Context(), []Spec{{Name: "data", Base: root}}, Cache{})
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

// A bare data name must not resolve to whichever alternative source sorts
// highest — "ucsc" and "ensembl" are different data, not different versions
// of the same data, so CompareVersions between them means nothing.
func TestSolveNameBareDataNotFound(t *testing.T) {
	cat := dataSource(t)

	res, found, err := cat.SolveName(t.Context(), nil, "", "grch38/genome")
	if err != nil || found {
		t.Errorf("SolveName(%q) = %+v, found=%v err=%v, want not found", "grch38/genome", res, found, err)
	}
}

// A data name given in full still resolves normally: only a genuine choice
// among data siblings is refused, not the case where exactly one satisfies.
func TestSolveNameExactDataStillResolves(t *testing.T) {
	cat := dataSource(t)

	res, found, err := cat.SolveName(t.Context(), nil, "", "grch38/genome/ucsc")
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if res.Name != "grch38/genome/ucsc" {
		t.Errorf("res.Name = %q, want grch38/genome/ucsc", res.Name)
	}
}

// A bare distro name is a namespace, not a module: it must not resolve to
// whichever sibling app (xfce4, rstudio-server, ...) happens to sort highest.
func TestSolveNameBareDistroNotFound(t *testing.T) {
	cat := solveSource(t)

	res, found, err := cat.SolveName(t.Context(), nil, "", "ubuntu24")
	if err != nil || found {
		t.Errorf("SolveName(%q) = %+v, found=%v err=%v, want not found", "ubuntu24", res, found, err)
	}
	// Even when it's also the distro being retried under — no self-prefixing.
	res, found, err = cat.SolveName(t.Context(), nil, "ubuntu24", "ubuntu24")
	if err != nil || found {
		t.Errorf("SolveName(%q, distro %q) = %+v, found=%v err=%v, want not found", "ubuntu24", "ubuntu24", res, found, err)
	}
}

func TestSolveInstalledFlatOverlayWithoutRecipe(t *testing.T) {
	installed := map[string][]string{"ubuntu24/xfce4": {"/images/ubuntu24--xfce4.sqf"}}

	name, path, found, err := SolveInstalled(context.Background(), installed, "ubuntu24", "xfce4")
	if err != nil || !found || name != "ubuntu24/xfce4" || path != "/images/ubuntu24--xfce4.sqf" {
		t.Fatalf("got %q %q %v %v", name, path, found, err)
	}
	if _, _, found, _ := SolveInstalled(context.Background(), installed, "ubuntu24", "nothing"); found {
		t.Error("an uninstalled name resolved")
	}
}

// A bare or partial name completes only to a version that starts with a digit. A data overlay ends in a label, so it is named in full.
func TestSolveInstalledCompletesOnlyToANumberedVersion(t *testing.T) {
	installed := map[string][]string{
		"grch38/genome/gencode": {"/images/data.sqf"},
		"samtools/1.24":         {"/images/samtools.sqf"},
		"ubuntu24/r/4.6.1":      {"/images/r461.sqf"},
		"ubuntu24/r/4.6.0":      {"/images/r460.sqf"},
		"ubuntu24/xfce4":        {"/images/xfce4.sqf"},
	}
	solve := func(raw string) (string, bool) {
		name, _, found, err := SolveInstalled(context.Background(), installed, "ubuntu24", raw)
		if err != nil {
			t.Fatal(err)
		}
		return name, found
	}

	for raw, want := range map[string]string{
		"samtools":              "samtools/1.24",
		"samtools/1":            "samtools/1.24",
		"ubuntu24/r/4.6":        "ubuntu24/r/4.6.1",
		"r/4.6":                 "ubuntu24/r/4.6.1",
		"r":                     "ubuntu24/r/4.6.1",
		"xfce4":                 "ubuntu24/xfce4", // no version: found as written
		"grch38/genome/gencode": "grch38/genome/gencode",
	} {
		if name, found := solve(raw); !found || name != want {
			t.Errorf("%q = %q, found=%v, want %q", raw, name, found, want)
		}
	}
	for _, raw := range []string{"grch38/genome", "grch38", "grch38/genome/gen"} {
		if name, found := solve(raw); found {
			t.Errorf("%q completed to %q", raw, name)
		}
	}
}

// A tool's version offers the newest installed in its list, else default=, else the newest listed; any other axis offers only default=.
func TestAxisDefaults(t *testing.T) {
	entry := &recipe.Entry{
		Deps: []string{"star/{star_version}", "grch38/gtf/gencode/{gencode_version}"},
		PH: map[string][]string{
			"star_version":    {"2.7.9a", "2.7.11b", "2.7.10a"},
			"gencode_version": {"48", "49", "50"},
			"read_length":     {"101", "151", "*"},
		},
	}
	have := func(installed ...string) Have {
		return func(name string) []string {
			if name == "star" {
				return installed
			}
			return nil
		}
	}
	for _, tc := range []struct {
		name     string
		have     Have
		defaults map[string]string
		want     map[string]string
	}{
		{"nothing installed takes the newest listed, whatever the order", nil, nil, map[string]string{"star_version": "2.7.11b"}},
		{"the newest installed in the list", have("2.7.10a", "2.7.9a", "2.8.0"), nil, map[string]string{"star_version": "2.7.10a"}},
		{"default= when nothing listed is installed", have("2.8.0"), map[string]string{"star_version": "2.7.9a"}, map[string]string{"star_version": "2.7.9a"}},
		{"installed beats default=", have("2.7.10a"), map[string]string{"star_version": "2.7.9a"}, map[string]string{"star_version": "2.7.10a"}},
		{"other axes offer default= only", nil, map[string]string{"read_length": "151"}, map[string]string{"star_version": "2.7.11b", "read_length": "151"}},
	} {
		entry.PHDefault = tc.defaults
		if got := AxisDefaults(entry, tc.have); !maps.Equal(got, tc.want) {
			t.Errorf("%s: AxisDefaults = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A dependency with a range takes the newest installed release in it, the distro tried for a bare tool name.
func TestSolveInstalledDepTakesTheNewestInRange(t *testing.T) {
	installed := map[string][]string{
		"samtools/1.9":     {"/images/s19.sqf"},
		"samtools/1.22":    {"/images/s122.sqf"},
		"samtools/1.30":    {"/images/s130.sqf"},
		"ubuntu24/r/4.5.1": {"/images/r451.sqf"},
	}
	for _, tc := range []struct {
		dep  module.Dep
		want string
	}{
		{module.Dep{Name: "samtools", Version: "1", Min: "1.10", Max: "1.25"}, "samtools/1.22"},
		{module.Dep{Name: "samtools", Min: "1.25"}, "samtools/1.30"},
		{module.Dep{Name: "r", Min: "4.5"}, "ubuntu24/r/4.5.1"},
		{module.Dep{Name: "samtools", Min: "2"}, ""},
	} {
		name, _, found := SolveInstalledDep(installed, "ubuntu24", tc.dep)
		if name != tc.want || found != (tc.want != "") {
			t.Errorf("%s = %q, %v; want %q", tc.dep, name, found, tc.want)
		}
	}
}
