package recipe

import (
	"errors"
	"strings"
	"testing"
)

// #PH: and #TARGET: must agree, and a recipe that breaks it is refused when it is read.
func TestParseRefusesPlaceholderProblems(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string // substring of the expected problem; empty means sound
	}{
		{"sound", "#PH: v values=1,2\n#TARGET:tool/{{v}}\n#INPUT: bin arch=noarch url=https://x/{{v}}.tgz\necho\n", ""},
		{"PH without TARGET", "#PH: v values=1,2\necho\n", "there is no #TARGET:"},
		{"PH missing from TARGET", "#PH: v values=1,2\n#PH: w values=3\n#TARGET:tool/{{v}}\necho\n", "#PH: w is declared"},
		{"TARGET token without any PH", "#TARGET:tool/{{v}}\necho\n", "there is no #PH: v"},
		{"target outside the name rule", "#PH: a values=x\n#TARGET:../x/{{a}}\necho\n", "../x/{{a}}: .."},
		{"target with a blank", "#PH: a values=x\n#TARGET:foo bar/{{a}}\necho\n", "foo bar/{{a}}: ' ' is not allowed in a name"},
		{"adjacent open-ended", "#PH: a values=x,*\n#PH: b values=y,*\n#TARGET:tool/{{a}}{{b}}\necho\n", "adjacent and both are open-ended"},
		{"SOURCE token without PH", "#PH: v values=1,2\n#TARGET:tool/{{v}}\n#INPUT: bin arch=noarch url=https://x/{{other}}.tgz\necho\n", "3: #INPUT: uses {{other}}"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse("tool-template", strings.NewReader(tt.text))
			if tt.want == "" {
				if err != nil {
					t.Fatalf("sound recipe refused: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want ErrInvalid containing %q", err, tt.want)
			}
		})
	}
}

// A recipe may restate the type it has, but a declaration that disagrees is refused rather than read as silence.
func TestParseChecksTheDeclaredType(t *testing.T) {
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
			_, err := Parse(tc.path, strings.NewReader(text))
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (!errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("err = %v, want ErrInvalid mentioning %q", err, tc.wantErr)
			}
		})
	}
}

// A script that never reads $CNT_BUILD_PREFIX is refused for a build, a definition is not, and a comment does not count as a read.
func TestCheckBuildable(t *testing.T) {
	for path, tc := range map[string]struct {
		text string
		want error
	}{
		"recipes/a/1.0":    {"#!/bin/bash\ncp tool \"$CNT_BUILD_PREFIX/bin/\"\n", nil},
		"recipes/b/1.0":    {"#!/bin/bash\ncp tool \"${CNT_BUILD_PREFIX}/bin/\"\n", nil},
		"recipes/c/1.0":    {"#!/bin/bash\necho hi\n", ErrNoBuildPrefix},
		"recipes/d/1.0":    {"#!/bin/bash\n# $CNT_BUILD_PREFIX\necho hi\n", ErrNoBuildPrefix},
		"recipes/e/os.def": {"Bootstrap: docker\nFrom: ubuntu:24.04\n", nil},
	} {
		rec, err := Parse(path, strings.NewReader(tc.text))
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if got := rec.CheckBuildable(); !errors.Is(got, tc.want) {
			t.Errorf("%s: CheckBuildable = %v, want %v", path, got, tc.want)
		}
	}
}
