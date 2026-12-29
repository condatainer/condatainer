package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/testenv"
)

func TestFormatPackageLinePutsDescriptionOnSecondLine(t *testing.T) {
	pkg := PackageInfo{
		Name:        "ubuntu24/simple-os",
		Type:        artifact.TypeOS,
		Source:      "test",
		Description: "Small OS overlay providing jq",
	}

	got := formatPackageLine(pkg, "")
	if !strings.Contains(got, "\n  "+pkg.Description) {
		t.Fatalf("formatPackageLine = %q, want an indented description line", got)
	}
	if strings.Contains(strings.SplitN(got, "\n", 2)[0], pkg.Description) {
		t.Fatalf("description remained on the metadata line: %q", got)
	}
}

func TestFormatDescriptionWrapsAndIndents(t *testing.T) {
	got := formatDescription("one two three four", 2, 12)
	want := "  one two\n  three four"
	if got != want {
		t.Fatalf("formatDescription = %q, want %q", got, want)
	}
}

func TestFormatListDescriptionUsesSecondLine(t *testing.T) {
	got := formatListDescription("hello/1.0", "one two three four", 13)
	want := "hello/1.0\n  one two\n  three four"
	if got != want {
		t.Fatalf("formatListDescription = %q, want %q", got, want)
	}
}

// A recipe this machine cannot build is listed with the architectures it needs.
func TestSearchMarksARecipeThisMachineCannotBuild(t *testing.T) {
	plain := formatPackageLine(PackageInfo{Name: "cellranger/9.0.1", NeedsArch: "amd64"}, "")
	if !strings.Contains(plain, "needs amd64") {
		t.Errorf("plain line = %q, want it to say the recipe needs amd64", plain)
	}
	template := formatTemplateLine(PackageInfo{Name: "cellranger", IsTemplate: true, NeedsArch: "amd64"})
	if !strings.Contains(template, "needs amd64") {
		t.Errorf("template line = %q, want it to say the recipe needs amd64", template)
	}
	if got := formatPackageLine(PackageInfo{Name: "hello/1.0"}, ""); strings.Contains(got, "needs") {
		t.Errorf("a buildable recipe was marked: %q", got)
	}
}

// A template is one record holding every value of each placeholder, whatever a search matched.
func TestSearchDocListsATemplate(t *testing.T) {
	entry := &recipe.Entry{Type: artifact.TypeData, Deps: []string{"star/{{star_version}}"}, Arch: []recipe.Arch{"amd64"}}
	doc := recipesDoc([]PackageInfo{{
		Name: "grch38/star", Source: "cnt", Path: "recipes/star.sh", IsTemplate: true, Entry: entry,
		TargetTemplate: "grch38/star/{{star_version}}", PHNames: []string{"star_version"},
		PH: map[string][]string{"star_version": {"2.7.11b", "2.7.10a"}}, Matched: map[string]bool{"star_version=2.7.10a": true},
	}}, func(string) string { return "" }, nil)
	if len(doc.Recipes) != 1 {
		t.Fatalf("recipes = %+v", doc.Recipes)
	}
	got := doc.Recipes[0]
	if got.Template == nil || !slices.Equal(got.Template.Values["star_version"], []string{"2.7.11b", "2.7.10a"}) ||
		got.Type != artifact.TypeData || got.Source != "cnt" ||
		got.Recipe != "recipes/star.sh" || !slices.Equal(got.BuildsOn, []string{"amd64"}) || !got.Buildable {
		t.Errorf("template = %+v", got)
	}
}

func TestFormatDescriptionWithNoWidthStaysOnOneLine(t *testing.T) {
	if got, want := formatDescription("one two three four", 2, 0), "  one two three four"; got != want {
		t.Fatalf("formatDescription = %q, want %q", got, want)
	}
}

// writeRecipeSource makes a source of one data template, tool/{1,2}/{31,*}, and one app, other/1.0, the only one configured for the test.
func writeRecipeSource(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	for path, content := range map[string]string{
		"recipes/tool-template": "#!/bin/bash\n#DESC: An aligner\n#TARGET: tool/{{v}}/k{{k}}\n#PH: v values=2,1\n#PH: k values=31,*\n",
		"recipes/other/1.0":     "#!/bin/bash\necho $CNT_BUILD_PREFIX\n",
	} {
		p := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(testenv.Recipe(p, content)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	searchCmd.SetContext(context.Background())
	prev := config.Global.Sources
	config.Global.Sources = []catalog.Spec{{Name: "lab", Base: root}}
	config.ResetCatalog()
	t.Cleanup(func() { config.Global.Sources = prev; config.ResetCatalog() })
	stubCondaPackage(t, func(string) ([]conda.CondaSearchResult, error) { return nil, nil })
}

// stubCondaPackage answers the lookup of one Conda package with find.
func stubCondaPackage(t *testing.T, find func(name string) ([]conda.CondaSearchResult, error)) {
	t.Helper()
	old := condaPackage
	condaPackage = func(_ context.Context, name string) ([]conda.CondaSearchResult, error) { return find(name) }
	t.Cleanup(func() { condaPackage = old })
}

// searchNames runs search and returns the names it lists.
func searchNames(t *testing.T, terms []string) []string {
	t.Helper()
	searchJSON = true
	t.Cleanup(func() { searchJSON = false; searchCmd.SetOut(nil) })
	var out bytes.Buffer
	searchCmd.SetOut(&out)
	if err := runSearch(searchCmd, terms); err != nil {
		t.Fatal(err)
	}
	var doc report.Recipes
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range doc.Recipes {
		names = append(names, r.Name)
	}
	return names
}

func TestSearchMatchesATemplateByTheNamesItBuilds(t *testing.T) {
	writeRecipeSource(t)
	const header = "tool-template"
	for _, tc := range []struct{ terms, want []string }{
		{[]string{"other"}, []string{"other/1.0"}},
		{[]string{"tool", "2"}, []string{header}},
		{[]string{"tool/2/k25"}, []string{header}},
		{[]string{"tool/2/k*"}, []string{header}},
		{[]string{"tool", "k25"}, nil},
		{[]string{"tool/3/k31"}, nil},
	} {
		if got := searchNames(t, tc.terms); !slices.Equal(got, tc.want) {
			t.Errorf("search %v = %v, want %v", tc.terms, got, tc.want)
		}
	}
}

// A search reads the names, and the descriptions only with --desc.
func TestSearchSearchesDescriptionsWhenAsked(t *testing.T) {
	writeRecipeSource(t)
	t.Cleanup(func() { searchDesc = false })
	if got := searchNames(t, []string{"aligner"}); got != nil {
		t.Errorf("without --desc: %v", got)
	}
	searchDesc = true
	if got := searchNames(t, []string{"aligner"}); !slices.Equal(got, []string{"tool-template"}) {
		t.Errorf("with --desc: %v", got)
	}
}

// Numbers in a row are a range, a long list is shortened, and one a search narrows is the values it matches and how many there are.
func TestFormatTemplateValues(t *testing.T) {
	vals := []string{"10.1", "10.0", "9.0", "8.0", "7.1", "7.0"}
	matched := map[string]bool{"v=10.1": true, "v=10.0": true}
	for _, tc := range []struct {
		pkg  PackageInfo
		vals []string
		want string
	}{
		{PackageInfo{}, vals, "10.1, ..., 7.0  (6 values)"},
		{PackageInfo{}, []string{"2", "1", "*"}, "2, 1, *"},
		{PackageInfo{}, []string{"9", "8", "7", "6", "5", "4", "2", "*"}, "9..4, 2, *"},
		{PackageInfo{Matched: map[string]bool{"v=9": true, "v=8": true, "v=7": true}}, []string{"9", "8", "7", "6"}, "9, 8, 7  (3 of 4)"},
		{PackageInfo{Matched: matched}, vals, "10.1, 10.0  (2 of 6)"},
		{PackageInfo{Matched: matched}, []string{"10.1", "9.0", "*"}, "10.1, *  (1 of 2)"},
		{PackageInfo{Matched: matched}, []string{"9.0", "*"}, "*"},
	} {
		if got := formatTemplateValues(tc.pkg, "v", tc.vals, 4); got != tc.want {
			t.Errorf("values %v = %q, want %q", tc.vals, got, tc.want)
		}
	}
}

func TestSearchTypeListsOnlyTheTypesAsked(t *testing.T) {
	writeRecipeSource(t)
	t.Cleanup(func() { searchTypes = nil })
	for _, tc := range []struct {
		types []artifact.Type
		term  string
		want  error
	}{
		{[]artifact.Type{artifact.TypeOS, artifact.TypeApp}, "other", nil},
		{[]artifact.Type{artifact.TypeOS, artifact.TypeApp}, "tool/2", errNoRecipesMatch},
		{[]artifact.Type{artifact.TypeData}, "tool/2", nil},
		{[]artifact.Type{artifact.TypeData}, "other", errNoRecipesMatch},
		{[]artifact.Type{artifact.TypeOS}, "", errNoRecipesMatch},
	} {
		searchTypes = tc.types
		if err := runSearch(searchCmd, []string{tc.term}); !errors.Is(err, tc.want) {
			t.Errorf("search %q of types %v = %v, want %v", tc.term, tc.types, err, tc.want)
		}
	}
}

func TestFormatLinesNameTheType(t *testing.T) {
	plain := formatPackageLine(PackageInfo{Name: "a/1", Type: artifact.TypeOS, IsInstalled: true, Source: "cnt"}, "")
	template := formatTemplateLine(PackageInfo{Name: "b", Type: artifact.TypeData, IsTemplate: true, Source: "cnt"})
	if !strings.Contains(plain, "(os, ") || !strings.Contains(template, "data, ") {
		t.Errorf("lines = %q and %q, want the type first", plain, template)
	}
}

func TestSearchFailsWithNothingToList(t *testing.T) {
	writeRecipeSource(t)
	if err := runSearch(searchCmd, []string{"nosuch"}); !errors.Is(err, errNoRecipesMatch) {
		t.Errorf("a miss = %v, want errNoRecipesMatch", err)
	}
	config.Global.Sources = []catalog.Spec{{Name: "gone", Base: filepath.Join(t.TempDir(), "gone")}}
	config.ResetCatalog()
	if err := runSearch(searchCmd, nil); !errors.Is(err, errNoRecipes) {
		t.Errorf("search with no source to read = %v, want errNoRecipes", err)
	}
}

// Each side refuses the other's flags, and --conda takes one name.
func TestSearchRefusesFlagsOfTheOtherSide(t *testing.T) {
	writeRecipeSource(t)
	flags := searchCmd.Flags()
	t.Cleanup(func() { searchConda, searchLimit = false, 100 })
	for _, tc := range []struct {
		conda bool
		flag  string
		limit int
		args  []string
		want  error
	}{
		{false, "channel", 100, []string{"x"}, errNeedsConda},
		{false, "limit", 100, []string{"x"}, errNeedsConda},
		{true, "type", 100, []string{"x"}, errRecipesOnly},
		{true, "source", 100, []string{"x"}, errRecipesOnly},
		{true, "desc", 100, []string{"x"}, errRecipesOnly},
		{true, "", 100, nil, errOneCondaName},
		{true, "", 100, []string{"x", "y"}, errOneCondaName},
		{true, "limit", 0, []string{"x"}, errSearchLimit},
		{true, "limit", 1001, []string{"x"}, errSearchLimit},
	} {
		searchConda, searchLimit = tc.conda, tc.limit
		if tc.flag != "" {
			flags.Lookup(tc.flag).Changed = true
		}
		err := runSearch(searchCmd, tc.args)
		if tc.flag != "" {
			flags.Lookup(tc.flag).Changed = false
		}
		if !errors.Is(err, tc.want) {
			t.Errorf("conda %v, --%s, %v: %v, want %v", tc.conda, tc.flag, tc.args, err, tc.want)
		}
	}
}

// A search for one plain name that no recipe matches names the Conda search.
func TestSearchNamesTheCondaSearch(t *testing.T) {
	writeRecipeSource(t)
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"nosuch"}, true},
		{[]string{"nosuch", "x"}, false},
		{[]string{"nosuch/1.0"}, false},
		{[]string{"nosuch*"}, false},
	} {
		err := runSearch(searchCmd, tc.args)
		if !errors.Is(err, errNoRecipesMatch) || strings.Contains(err.Error(), "search --conda nosuch`") != tc.want {
			t.Errorf("search %v: %v", tc.args, err)
		}
	}
}

// One plain name also lists the Conda package of that name, unless a recipe has the name or the search leaves out apps or names a source.
func TestSearchListsTheCondaPackageOfOneName(t *testing.T) {
	writeRecipeSource(t)
	stubCondaPackage(t, func(name string) ([]conda.CondaSearchResult, error) {
		return []conda.CondaSearchResult{{Name: name, Channel: "lab", Versions: []string{"3"}}}, nil
	})
	source := searchCmd.Flags().Lookup("source")
	t.Cleanup(func() { searchTypes, searchDesc, source.Changed = nil, false, false })
	for _, tc := range []struct {
		args   []string
		types  []artifact.Type
		desc   bool
		source bool
		want   bool
	}{
		{args: []string{"zlib"}, want: true},
		{args: []string{"too"}, want: true},
		{args: []string{"tool"}, want: true},
		{args: []string{"other"}},
		{args: []string{"tool", "2"}},
		{args: []string{"oth*"}},
		{args: []string{"too"}, desc: true, want: true},
		{args: []string{"too"}, types: []artifact.Type{artifact.TypeOS, artifact.TypeApp}, want: true},
		{args: []string{"too"}, types: []artifact.Type{artifact.TypeData}},
		{args: []string{"too"}, source: true},
	} {
		searchTypes, searchDesc, source.Changed = tc.types, tc.desc, tc.source
		out, err := captureStdout(t, func() error { return runSearch(searchCmd, tc.args) })
		if err != nil {
			t.Fatalf("search %+v: %v", tc, err)
		}
		if got := strings.Contains(out, "(lab)\n  - version:  3"); got != tc.want {
			t.Errorf("search %+v lists the package: %v, want %v\n%s", tc, got, tc.want, out)
		}
	}
	searchTypes, searchDesc, source.Changed = nil, false, false
	stubCondaPackage(t, func(string) ([]conda.CondaSearchResult, error) { return nil, errors.New("no answer") })
	if out, err := captureStdout(t, func() error { return runSearch(searchCmd, []string{"too"}) }); err != nil || !strings.Contains(out, "tool-template") {
		t.Errorf("a failed lookup hides the recipes: %v\n%s", err, out)
	}
}

func TestFormatCondaPackageShortensTheVersions(t *testing.T) {
	r := conda.CondaSearchResult{Name: "x", Channel: "lab", Summary: "A tool", Versions: []string{"6", "5", "4", "3", "2", "1"}}
	if got, want := formatCondaPackage(r), "x (lab)\n  A tool\n  - version:  6, ..., 1  (6 values)"; got != want {
		t.Errorf("package = %q, want %q", got, want)
	}
	r.Versions = r.Versions[4:]
	if got, want := formatCondaPackage(r), "x (lab)\n  A tool\n  - version:  2, 1"; got != want {
		t.Errorf("package = %q, want %q", got, want)
	}
}

func TestTheExactPackageComesFirst(t *testing.T) {
	pkg := func(name, channel string, versions ...string) conda.CondaSearchResult {
		return conda.CondaSearchResult{Name: name, Channel: channel, Versions: versions}
	}
	names := func(list []conda.CondaSearchResult) (out []string) {
		for _, r := range list {
			out = append(out, r.Channel+"::"+r.Name)
		}
		return out
	}
	similar := []conda.CondaSearchResult{pkg("apistar", "a", "1"), pkg("star", "b", "2"), pkg("star", "c", "1")}
	got := names(withExactFirst([]conda.CondaSearchResult{pkg("star", "b", "2")}, similar))
	if want := []string{"b::star", "a::apistar", "c::star"}; !slices.Equal(got, want) {
		t.Errorf("results = %v, want %v", got, want)
	}
	got = names(withExactFirst([]conda.CondaSearchResult{pkg("star", "d")}, similar[:1]))
	if want := []string{"a::apistar"}; !slices.Equal(got, want) {
		t.Errorf("with no version for this machine: %v, want %v", got, want)
	}
}

func TestAvailIsSearch(t *testing.T) {
	for _, name := range []string{"avail", "av"} {
		if cmd, _, err := rootCmd.Find([]string{name}); err != nil || cmd != searchCmd {
			t.Errorf("%s = %v, %v; want search", name, cmd, err)
		}
	}
}
