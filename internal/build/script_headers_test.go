package build

import (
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
		// An empty component would make key.Role's component match silently fail, downgrading a real dependency to build history.
		{name: "RejectsAnEmptyComponent", content: "#!/bin/bash\n#TARGET: star//index\n", wantErr: true},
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
