package catalog

import (
	"errors"
	"strings"
	"testing"
)

// A recipe may restate the type it has, but a declaration that disagrees is refused rather than read as silence.
func TestParseRecipeChecksTheDeclaredType(t *testing.T) {
	for _, tc := range []struct{ name, path, declared, wantErr string }{
		{"app", "recipes/x/1.0", "app", ""},
		{"data", "recipes/x/1.0", "data", ""},
		{"a def restating its own type", "recipes/ubuntu24/x.def", "os", ""},
		{"nothing declared", "recipes/x/1.0", "", ""},
		{"env is never declarable", "recipes/x/1.0", "env", "overlay freeze"},
		{"a def declaring another type", "recipes/ubuntu24/x.def", "data", "#TYPE: data, but the recipe is os"},
		{"nonsense", "recipes/x/1.0", "container", "#TYPE: container"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := "echo\n"
			if tc.declared != "" {
				text = "#TYPE: " + tc.declared + "\n" + text
			}
			_, err := ParseRecipe(tc.path, strings.NewReader(text))
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (!errors.Is(err, ErrInvalidRecipe) || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("err = %v, want ErrInvalidRecipe mentioning %q", err, tc.wantErr)
			}
		})
	}
}
