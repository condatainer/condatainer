package build

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/build/recipe"
)

func writeScript(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "build.sh")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExternalTarget(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
		wantErr bool
	}{
		{name: "NoTargetIsEmpty", content: "#!/bin/bash\necho hello\n", want: ""},
		{name: "DeclaredTarget", content: "#!/bin/bash\n#TARGET: star/2.7.11b/index\n", want: "star/2.7.11b/index"},
		// The same normalization every other name goes through, so a script and a recipe cannot disagree about what they named.
		{name: "TargetIsNormalized", content: "#!/bin/bash\n#TARGET: /star/2.7.11b/index/\n", want: "star/2.7.11b/index"},
		// An external build has no #PH: values, so a pattern could never be filled in.
		{name: "RejectsAPlaceholder", content: "#!/bin/bash\n#TARGET: star/{{v}}/index\n#PH: v values=1\n", wantErr: true},
		{name: "RejectsAnEmptyComponent", content: "#!/bin/bash\n#TARGET: star//index\n", wantErr: true},
		{name: "RejectsACharacterNoNameHas", content: "#!/bin/bash\n#TARGET: star:2/index\n", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ExternalTarget(writeScript(t, tt.content))
			if tt.wantErr != (err != nil) || got != tt.want {
				t.Fatalf("ExternalTarget() = %q, %v; want %q, error %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

// An external script is read as a recipe is, so it is refused for what a recipe is refused for.
func TestExternalScriptAnswersToTheRecipeRules(t *testing.T) {
	for _, content := range []string{
		"#!/bin/bash\n#TYPE: tool\n",
		"#!/bin/bash\n#DEPS: samtools/1.22\n",
		"#!/bin/bash\n#TARGET: tool/1.0\n#INPUT: pkg url=https://example.org/x\n",
	} {
		if _, err := ExternalTarget(writeScript(t, content)); !errors.Is(err, recipe.ErrInvalid) {
			t.Errorf("%q: err = %v, want recipe.ErrInvalid", content, err)
		}
	}
}

// A script and a Conda file are bound into the build, so a path Apptainer splits is refused. A definition is not bound.
func TestABuildFileInAFolderWithACommaIsRefused(t *testing.T) {
	images := t.TempDir()
	dir := filepath.Join(t.TempDir(), "a,b")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "t.def"), []byte("Bootstrap: docker\nFrom: alpine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	external := func(file string, isDef bool) error {
		_, err := FromExternalSource(context.Background(), filepath.Join(images, "x"), filepath.Join(dir, file), isDef, images, false)
		return err
	}
	if err := external("s.sh", false); !errors.Is(err, ErrSourcePath) {
		t.Errorf("script: err = %v, want ErrSourcePath", err)
	}
	if _, err := NewCondaObjectWithSource("x", filepath.Join(dir, "e.yml"), images, false); !errors.Is(err, ErrSourcePath) {
		t.Errorf("Conda file: err = %v, want ErrSourcePath", err)
	}
	if err := external("t.def", true); err != nil {
		t.Errorf("definition: %v", err)
	}
}
