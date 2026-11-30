package catalog

import (
	"errors"
	"strings"
	"testing"
)

// #PH: and #TARGET: must agree, and a recipe that breaks it is refused when it is read.
func TestParseRecipeRefusesPlaceholderProblems(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string // substring of the expected problem; empty means sound
	}{
		{"sound", "#PH: v values=1,2\n#TARGET:tool/{v}\n#SOURCE: bin arch=noarch url=https://x/{v}.tgz\necho\n", ""},
		{"PH without TARGET", "#PH: v values=1,2\necho\n", "there is no #TARGET:"},
		{"PH missing from TARGET", "#PH: v values=1,2\n#PH: w values=3\n#TARGET:tool/{v}\necho\n", "#PH: w is declared"},
		{"TARGET token without any PH", "#TARGET:tool/{v}\necho\n", "there is no #PH: v"},
		{"adjacent open-ended", "#PH: a values=x,*\n#PH: b values=y,*\n#TARGET:tool/{a}{b}\necho\n", "adjacent and both are open-ended"},
		{"SOURCE token without PH", "#PH: v values=1,2\n#TARGET:tool/{v}\n#SOURCE: bin arch=noarch url=https://x/{other}.tgz\necho\n", "#SOURCE on line 3: uses {other}"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseRecipe("tool-template", strings.NewReader(tt.text))
			if tt.want == "" {
				if err != nil {
					t.Fatalf("sound recipe refused: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrInvalidRecipe) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want ErrInvalidRecipe containing %q", err, tt.want)
			}
		})
	}
}

// A recipe builds where its sources are. No source and noarch build anywhere.
func TestBuildableOn(t *testing.T) {
	tests := []struct {
		arch    string
		text    string
		wantErr bool
	}{
		{"arm64", "echo\n", false},
		{"arm64", "#SOURCE: jar arch=noarch url=https://a\necho\n", false},
		{"amd64", "#SOURCE: bin arch=amd64 url=https://a\necho\n", false},
		{"arm64", "#SOURCE: bin arch=amd64 url=https://a\necho\n", true},
		{"arm64", "#SOURCE: bin arch=amd64,arm64 prompt=p\necho\n", false},
	}
	for _, tt := range tests {
		rec := parse(t, "jq/1.7", tt.text)
		err := rec.BuildableOn(tt.arch)
		if tt.wantErr != (err != nil) || tt.wantErr && !errors.Is(err, ErrUnsupportedArch) {
			t.Errorf("%q on %s: err = %v, wantErr %v", tt.text, tt.arch, err, tt.wantErr)
		}
	}
}
