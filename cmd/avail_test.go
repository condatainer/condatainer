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

	got := formatPackageLine(pkg, "", true)
	if !strings.Contains(got, "\n  "+pkg.Description) {
		t.Fatalf("formatPackageLine = %q, want an indented description line", got)
	}
	if strings.Contains(strings.SplitN(got, "\n", 2)[0], pkg.Description) {
		t.Fatalf("description remained on the metadata line: %q", got)
	}
}

func TestFormatPackageLineCanHideDescription(t *testing.T) {
	pkg := PackageInfo{Name: "hello/1.0", Description: "distinct description"}
	if got := formatPackageLine(pkg, "", false); strings.Contains(got, pkg.Description) {
		t.Fatalf("formatPackageLine = %q, want no description", got)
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
func TestAvailMarksARecipeThisMachineCannotBuild(t *testing.T) {
	plain := formatPackageLine(PackageInfo{Name: "cellranger/9.0.1", NeedsArch: "amd64"}, "", false)
	if !strings.Contains(plain, "needs amd64") {
		t.Errorf("plain line = %q, want it to say the recipe needs amd64", plain)
	}
	template := formatTemplateLine(PackageInfo{Name: "cellranger", IsTemplate: true, NeedsArch: "amd64"}, false)
	if !strings.Contains(template, "needs amd64") {
		t.Errorf("template line = %q, want it to say the recipe needs amd64", template)
	}
	if got := formatPackageLine(PackageInfo{Name: "hello/1.0"}, "", false); strings.Contains(got, "needs") {
		t.Errorf("a buildable recipe was marked: %q", got)
	}
}

// A template is one record holding every value of each placeholder. A variant has
// the one value it was expanded with and its dependencies filled in.
func TestAvailDocListsTemplatesAndVariants(t *testing.T) {
	entry := &recipe.Entry{Type: artifact.TypeData, Deps: []string{"star/{{star_version}}"}, Arch: []recipe.Arch{"amd64"}}
	template := PackageInfo{
		Name: "grch38/star", Source: "cnt", Path: "recipes/star.sh", IsTemplate: true, Entry: entry,
		TargetTemplate: "grch38/star/{{star_version}}", PHNames: []string{"star_version"},
		PH: map[string][]string{"star_version": {"2.7.11b", "2.7.10a"}},
	}
	variant := PackageInfo{
		Name: "grch38/star/2.7.11b", Source: "cnt", Path: "recipes/star.sh", IsInstalled: true, Entry: entry,
		TargetTemplate: "grch38/star/{{star_version}}", PH: map[string][]string{"star_version": {"2.7.11b"}},
	}
	noAlias := func(string) string { return "" }

	doc := availDoc([]PackageInfo{template, variant}, noAlias, nil)
	if len(doc.Recipes) != 2 {
		t.Fatalf("recipes = %+v", doc.Recipes)
	}
	got := doc.Recipes[0]
	if got.Template == nil || !slices.Equal(got.Template.Values["star_version"], []string{"2.7.11b", "2.7.10a"}) ||
		got.Template.Placeholders != nil || got.Type != artifact.TypeData || got.Source != "cnt" ||
		got.Recipe != "recipes/star.sh" || !slices.Equal(got.BuildsOn, []string{"amd64"}) || !got.Buildable {
		t.Errorf("template = %+v", got)
	}

	got = doc.Recipes[1]
	if got.Name != "grch38/star/2.7.11b" || !got.Installed || got.Template.Placeholders["star_version"] != "2.7.11b" ||
		got.Template.Values != nil || !slices.Equal(got.Deps, []string{"star/2.7.11b"}) {
		t.Errorf("variant = %+v", got)
	}
	if entry.Deps[0] != "star/{{star_version}}" {
		t.Error("filling in a variant changed the recipe's own dependencies")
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
		"recipes/tool-template": "#!/bin/bash\n#TARGET: tool/{{v}}/k{{k}}\n#PH: v values=2,1\n#PH: k values=31,*\n",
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
	availCmd.SetContext(context.Background())
	prev := config.Global.Sources
	config.Global.Sources = []catalog.Spec{{Name: "lab", Base: root}}
	config.ResetCatalog()
	t.Cleanup(func() { config.Global.Sources = prev; config.ResetCatalog() })
}

func TestAvailMatchesATemplateByTheNamesItBuilds(t *testing.T) {
	writeRecipeSource(t)
	t.Cleanup(func() { availExpand, availJSON = false, false; availCmd.SetOut(nil) })
	availJSON = true
	const header = "tool-template"
	for _, tc := range []struct {
		terms    []string
		plain    []string
		expanded []string
	}{
		{[]string{"other"}, []string{"other/1.0"}, []string{"other/1.0"}},
		{[]string{"tool", "2"}, []string{header}, []string{"tool/2/k31"}},
		{[]string{"tool/2/k25"}, []string{header}, []string{"tool/2/k25"}},
		{[]string{"tool/2/k*"}, []string{header}, []string{"tool/2/k31"}},
		{[]string{"tool", "k25"}, nil, nil},
		{[]string{"tool/3/k31"}, nil, nil},
	} {
		for _, availExpand = range []bool{false, true} {
			want := tc.plain
			if availExpand {
				want = tc.expanded
			}
			var out bytes.Buffer
			availCmd.SetOut(&out)
			if err := runAvail(availCmd, tc.terms); err != nil {
				t.Fatal(err)
			}
			var doc report.Recipes
			if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range doc.Recipes {
				got = append(got, r.Name)
			}
			if !slices.Equal(got, want) {
				t.Errorf("avail %v, expand %v = %v, want %v", tc.terms, availExpand, got, want)
			}
		}
	}
}

func TestAvailTypeListsOnlyTheTypesAsked(t *testing.T) {
	writeRecipeSource(t)
	t.Cleanup(func() { availTypes = nil })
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
		availTypes = tc.types
		if err := runAvail(availCmd, []string{tc.term}); !errors.Is(err, tc.want) {
			t.Errorf("avail %q of types %v = %v, want %v", tc.term, tc.types, err, tc.want)
		}
	}
}

func TestFormatLinesNameTheType(t *testing.T) {
	plain := formatPackageLine(PackageInfo{Name: "a/1", Type: artifact.TypeOS, IsInstalled: true, Source: "cnt"}, "", false)
	template := formatTemplateLine(PackageInfo{Name: "b", Type: artifact.TypeData, IsTemplate: true, Source: "cnt"}, false)
	if !strings.Contains(plain, "(os, ") || !strings.Contains(template, "data, ") {
		t.Errorf("lines = %q and %q, want the type first", plain, template)
	}
}

func TestAvailFailsWithNothingToList(t *testing.T) {
	writeRecipeSource(t)
	if err := runAvail(availCmd, []string{"nosuch"}); !errors.Is(err, errNoRecipesMatch) {
		t.Errorf("a miss = %v, want errNoRecipesMatch", err)
	}
	config.Global.Sources = []catalog.Spec{{Name: "gone", Base: filepath.Join(t.TempDir(), "gone")}}
	config.ResetCatalog()
	if err := runAvail(availCmd, nil); !errors.Is(err, errNoRecipes) {
		t.Errorf("avail with no source to read = %v, want errNoRecipes", err)
	}
}
