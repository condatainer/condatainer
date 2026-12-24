package archive_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/build/archive"
	"github.com/condatainer/condatainer/internal/catalog/source"
)

// A recipe passes the checks a source's own files answer to, plain and as a template.
func TestRecipeTextPassesLintAndFormat(t *testing.T) {
	layout := archive.Layout{Kind: archive.Linked, Strip: 1, Links: []string{"a", "my tool", "c"}}
	for name, r := range map[string]archive.Recipe{
		"plain": {
			Desc: "app 1.2.3", Step: layout.Script("app"),
			Inputs: []archive.Source{archive.SourceOf("amd64", "app.tar.gz", "https://example.org/app-1.2.3-linux-x64.tar.gz")},
		},
		"local": {
			Desc: "app 1.2.3", Step: archive.Layout{Kind: archive.Bare}.Script("app"),
			Inputs: []archive.Source{archive.SourceOf("arm64", "it's {{app}}\n", "")},
		},
		"template": {
			Desc: "App {{version}}", URL: "https://example.org", Target: "app/{{version}}", Versions: []string{"1.2.3", "1.2.0"},
			Inputs: []archive.Source{
				{Arch: "amd64", URL: "https://example.org/{{version}}/app-x64.tar.gz"},
				{Arch: "arm64", URL: "https://example.org/{{version}}/app-arm64.tar.gz"},
			},
			AutoUpdate: "ph.version source=github query=example/app regex=@semver",
			Step:       archive.Layout{Kind: archive.Single, Strip: 1, Member: "*/app"}.Script("app"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "recipes", "app-template")
			if name != "template" {
				path = filepath.Join(filepath.Dir(path), "app.sh")
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(r.Text()), 0o644); err != nil {
				t.Fatal(err)
			}
			linted, err := source.Lint([]string{path}, source.KindBuild, source.LevelDeprecated)
			if err != nil || len(linted.Findings) > 0 {
				t.Errorf("lint: %v, %+v\n%s", err, linted.Findings, r.Text())
			}
			formatted, err := source.Format([]string{path}, source.KindBuild, true)
			if err != nil || len(formatted.Changed) > 0 || len(formatted.Findings) > 0 {
				t.Errorf("format: %v, %+v\n%s", err, formatted, r.Text())
			}
		})
	}
}

// Only a link that can hold no secret is written into the recipe.
func TestSourceOf(t *testing.T) {
	for link, want := range map[string]archive.Source{
		"https://example.org/a.tar.gz":       {Arch: "amd64", URL: "https://example.org/a.tar.gz"},
		"https://example.org/a.tar.gz#frag":  {Arch: "amd64", URL: "https://example.org/a.tar.gz"},
		"https://example.org/a.tar.gz?sig=s": {Arch: "amd64", Prompt: "Link or path of a.tar.gz"},
		"https://me:pw@example.org/a.tar.gz": {Arch: "amd64", Prompt: "Link or path of a.tar.gz"},
		"https://example.org/{{v}}/a.tar.gz": {Arch: "amd64", Prompt: "Link or path of a.tar.gz"},
		"":                                   {Arch: "amd64", Prompt: "Link or path of a.tar.gz"},
	} {
		if got := archive.SourceOf("amd64", "a.tar.gz", link); got != want {
			t.Errorf("SourceOf(%q) = %+v, want %+v", link, got, want)
		}
	}
}
