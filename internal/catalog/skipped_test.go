package catalog

import (
	"errors"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// badDep is a #DEP: option no recipe reader takes, so its recipe does not read.
const badDep = "#DEP: star colour=red\n"

// dirSource writes recipes under a new directory source and returns its root.
func dirSource(t *testing.T, recipes map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, body := range recipes {
		p := filepath.Join(root, RecipesDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(testenv.Recipe(rel, body)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func openSources(t *testing.T, roots ...string) Catalog {
	t.Helper()
	var specs []Spec
	for i, root := range roots {
		specs = append(specs, Spec{Name: string(rune('a' + i)), Base: root})
	}
	cat, err := Open(t.Context(), specs, Cache{})
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

// A file or folder that cannot be opened is skipped as well, and claims the names it may hold.
func TestDirSourceSkipsWhatItCannotOpen(t *testing.T) {
	root := dirSource(t, map[string]string{
		"samtools/1.22":                   "#DESC: samtools\n",
		"samtools/.ipynb_checkpoints/1.0": "#DESC: a copy\n",
	})
	recipes := filepath.Join(root, RecipesDir)
	for link, target := range map[string]string{"gone": "nowhere", "folder": "samtools"} {
		if err := os.Symlink(target, filepath.Join(recipes, link)); err != nil {
			t.Fatal(err)
		}
	}
	// The recipes folder of the source is a link too.
	linked := t.TempDir()
	if err := os.Symlink(recipes, filepath.Join(linked, RecipesDir)); err != nil {
		t.Fatal(err)
	}
	later := dirSource(t, map[string]string{"folder/2.0": "#DESC: x\n", "gone": "#DESC: x\n", "other/1.0": "#DESC: x\n"})
	for _, first := range []string{root, linked} {
		cat := openSources(t, first, later)
		entries, err := cat[0].Entries(t.Context())
		if err != nil || len(entries) != 1 || entries["samtools/1.22"] == nil {
			t.Errorf("entries = %v, %v; want samtools/1.22 alone", entries, err)
		}
		for _, name := range []string{"folder/2.0", "gone"} {
			if _, found, err := cat.Lookup(t.Context(), name); found || !errors.Is(err, ErrSkippedRecipe) {
				t.Errorf("Lookup(%s) = %v, %v; want it refused, not taken from the next source", name, found, err)
			}
		}
		if _, found, err := cat.Lookup(t.Context(), "other/1.0"); !found || err != nil {
			t.Errorf("Lookup(other/1.0) = %v, %v; want the next source", found, err)
		}
	}
}

// One recipe that does not read is skipped. The source keeps the others.
func TestDirSourceSkipsABadRecipe(t *testing.T) {
	cat := openSources(t, dirSource(t, map[string]string{
		"samtools/1.22": "#DESC: samtools\n",
		"tool/1.0":      "#DESC: tool\n" + badDep,
	}))
	entries, err := cat[0].Entries(t.Context())
	if err != nil {
		t.Fatalf("Entries: %v; one bad recipe took the source down", err)
	}
	if _, ok := entries["samtools/1.22"]; !ok {
		t.Errorf("entries = %v, want the good recipe kept", entries)
	}
	if len(cat[0].Skipped) != 1 || cat[0].Skipped[0].Key != "tool/1.0" || !strings.Contains(cat[0].Skipped[0].Err.Error(), "colour") {
		t.Errorf("Skipped = %+v, want tool/1.0 with its error", cat[0].Skipped)
	}
}

// A skipped recipe keeps its name: a later source does not answer for it, and the listing does not show the later one.
func TestASkippedNameIsNotAnsweredByALaterSource(t *testing.T) {
	cat := openSources(t,
		dirSource(t, map[string]string{"tool/1.0": "#DESC: mine\n" + badDep}),
		dirSource(t, map[string]string{"tool/1.0": "#DESC: theirs\n"}),
	)
	if _, _, err := cat.Lookup(t.Context(), "tool/1.0"); !errors.Is(err, ErrSkippedRecipe) || !strings.Contains(err.Error(), "colour") {
		t.Errorf("Lookup = %v, want ErrSkippedRecipe with the recipe's error", err)
	}
	if _, listed := cat.Entries(t.Context())["tool/1.0"]; listed {
		t.Error("Entries lists the later source's tool/1.0 under the skipped name")
	}
}

// A skipped template claims every name its #TARGET: fits, the bare family name, and nothing beside it.
func TestASkippedTemplateClaimsItsNames(t *testing.T) {
	s := SkippedRecipe{Key: "cytoscape-template", Target: "cytoscape/{{version}}"}
	for _, name := range []string{"cytoscape/3.10.2", "cytoscape/9", "cytoscape", "cytoscape=3.10.2"} {
		if !s.Claims(name) {
			t.Errorf("Claims(%q) = false", name)
		}
	}
	for _, name := range []string{"cytoscapex/1", "other/1", "cytoscape-template/1"} {
		if s.Claims(name) {
			t.Errorf("Claims(%q) = true", name)
		}
	}
	data := SkippedRecipe{Key: "grch38/star-gencode-template", Target: "grch38/star/{{v}}/gencode{{g}}-{{r}}"}
	if !data.Claims("grch38/star/2.7.11b/gencode47-101") || !data.Claims("grch38/star") || data.Claims("grch38/genome/gencode") {
		t.Error("a data template claims the wrong names")
	}
	// With no #TARGET: to read, the file name decides.
	unread := SkippedRecipe{Key: "cytoscape-template"}
	if !unread.Claims("cytoscape/3.10.2") || !unread.Claims("cytoscape") || unread.Claims("cytoscapex") {
		t.Error("a template with no #TARGET: claims the wrong names")
	}
}

// The cytoscape case: a skipped template, and a later source that offers cytoscape.
// A bare name, a version and a version outside the menu all stop at the skipped recipe.
func TestASkippedTemplateStopsSolvingItsNames(t *testing.T) {
	cat := openSources(t,
		dirSource(t, map[string]string{"cytoscape-template": "#TARGET: cytoscape/{{version}}\n#PH: version:3.10.2\n" + badDep}),
		dirSource(t, map[string]string{"cytoscape/3.10.3": "#DESC: theirs\n"}),
	)
	for _, name := range []string{"cytoscape", "cytoscape/3.10.3", "cytoscape/9.9"} {
		_, found, err := cat.SolveName(t.Context(), nil, "", name)
		if found || !errors.Is(err, ErrSkippedRecipe) || !strings.Contains(err.Error(), "cytoscape-template") {
			t.Errorf("SolveName(%q) = %v, %v; want ErrSkippedRecipe naming the template", name, found, err)
		}
	}
}

// No source offers the name, so without the claim it would fall to conda.
func TestASkippedNameDoesNotFallToConda(t *testing.T) {
	cat := openSources(t, dirSource(t, map[string]string{"cytoscape-template": "#TARGET: cytoscape/{{version}}\n" + badDep}))
	if _, found, err := cat.SolveName(t.Context(), nil, "", "cytoscape"); found || !errors.Is(err, ErrSkippedRecipe) {
		t.Errorf("SolveName = %v, %v; want ErrSkippedRecipe, not a miss the conda fallback takes", found, err)
	}
	if _, found, err := cat.SolveName(t.Context(), nil, "", "samtools"); found || err != nil {
		t.Errorf("SolveName(samtools) = %v, %v; an unclaimed name is a plain miss", found, err)
	}
}

// An installed overlay runs without its recipe, so a skipped recipe does not stop it.
func TestAnInstalledOverlayResolvesPastASkippedRecipe(t *testing.T) {
	cat := openSources(t, dirSource(t, map[string]string{"cytoscape-template": "#TARGET: cytoscape/{{version}}\n" + badDep}))
	have := module.Have(func(name string) []string {
		if name == "cytoscape" {
			return []string{"3.10.2"}
		}
		return nil
	})
	for _, name := range []string{"cytoscape", "cytoscape/3.10.2"} {
		res, found, err := cat.SolveName(t.Context(), have, "", name)
		if !found || err != nil || res.Name != "cytoscape/3.10.2" {
			t.Errorf("SolveName(%q) = %+v, %v, %v; want the installed cytoscape/3.10.2", name, res, found, err)
		}
	}
}
