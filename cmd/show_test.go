package cmd

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/config"
)

// writeShowSource makes a source with a template of two values, one of a version, two plain recipes of one name, and one below the distro.
func writeShowSource(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	for path, content := range map[string]string{
		"recipes/ref/idx-template": "#!/bin/bash\n#DESC: Index {{v}}\n#TYPE: data\n#LICENSE: MIT\n#TARGET: ref/idx/{{v}}/k{{k}}\n#PH: v values=9..1 default=3\n#PH: k values=31,*\n#DEP: idx/{{v}}\n#DEP: other/1.0\n#NCPU: 16\n#INPUT: f arch=noarch prompt='The link of {{v}}'\n#ENV: IDX value={prefix} desc='Index {{v}}'\necho $CNT_BUILD_PREFIX $CNT_BUILD_INPUT_f\n",
		"recipes/ref/alt-template": "#!/bin/bash\n#TYPE: data\n#TARGET: ref/alt/{{v}}\n#PH: v values=2,1\necho $CNT_BUILD_PREFIX\n",
		"recipes/other/1.0":        "#!/bin/bash\necho $CNT_BUILD_PREFIX\n",
		"recipes/other/2.0":        "#!/bin/bash\necho $CNT_BUILD_PREFIX\n",
		"recipes/ubuntu24/r.def":   "#DESC: R\nBootstrap: docker\nFrom: ubuntu:24.04\n",
	} {
		p := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prev := config.Global.Sources
	config.Global.Sources = []catalog.Spec{{Name: "src", Base: root}}
	config.ResetCatalog()
	showCmd.SetContext(context.Background())
	t.Cleanup(func() { config.Global.Sources = prev; config.ResetCatalog() })
}

// A name is one recipe or variant, else every recipe that lacks only the version, as written and then under the distro.
func TestRecipesNamed(t *testing.T) {
	writeShowSource(t)
	ctx := context.Background()
	cat, err := config.OpenCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		want []string
	}{
		{"ref/idx-template", []string{"ref/idx-template"}},
		{"ref/idx/3/k25", []string{"ref/idx-template v=3"}},
		{"ref/alt", []string{"ref/alt-template"}},
		{"ref/idx", nil},
		{"ref/idx/3", nil},
		{"other", []string{"other/1.0", "other/2.0"}},
		{"r", []string{"ubuntu24/r"}},
		{"ref", nil},
		{"ref/idx/12/k31", nil},
	} {
		found, err := recipesNamed(ctx, cat, "ubuntu24", tc.name)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range found {
			label := r.Entry.Name
			if v := r.Vars["v"]; v != "" {
				label += " v=" + v
			}
			got = append(got, label)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// captureStdout runs fn and returns what it prints.
func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = write
	runErr := fn()
	os.Stdout = stdout
	write.Close()
	out, err := io.ReadAll(read)
	if err != nil {
		t.Fatal(err)
	}
	return string(out), runErr
}

func checkOutput(t *testing.T, name, out string, want, omit []string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(out, s) {
			t.Errorf("%s lacks %q:\n%s", name, s, out)
		}
	}
	for _, s := range omit {
		if strings.Contains(out, s) {
			t.Errorf("%s holds %q:\n%s", name, s, out)
		}
	}
}

// A template lists every value and keeps its tokens. A variant has its values filled in and no lists.
func TestShowPrintsATemplateAndAVariant(t *testing.T) {
	writeShowSource(t)
	for _, tc := range []struct {
		name       string
		want, omit []string
	}{
		{"ref/idx-template",
			[]string{"Name:          ref/idx-template", "Builds:        ref/idx/{{v}}/k{{k}}", "v (9), default 3:", "9..1", "k (1):", "31, *", "idx/{{v}}", "16 CPUs", "The link of {{v}}", "IDX={prefix}", "MIT", "src"}, nil},
		{"ref/idx/3/k25",
			[]string{"Name:          ref/idx-template", "Builds:        ref/idx/3/k25", "Index 3", "Depends on:    idx/3\n                 other/1.0\n", "The link of 3"}, []string{"Values", "{{"}},
		{"other/1.0", []string{"Name:          other/1.0", "no"}, []string{"Builds:", "Values", "Build", "Environment"}},
	} {
		out, err := captureStdout(t, func() error { return runShow(showCmd, []string{tc.name}) })
		if err != nil {
			t.Fatalf("%s: %v\n%s", tc.name, err, out)
		}
		checkOutput(t, tc.name, out, tc.want, tc.omit)
	}
}

func TestShowRefusesWhatNamesNothing(t *testing.T) {
	writeShowSource(t)
	for _, tc := range []struct{ arg, want string }{
		{"no/such/name", "no recipe or Conda package is named no/such/name"},
		{"lab::no/such/name", "no Conda package is named no/such/name in lab"},
		{"::x", "::x: no channel is given"},
		{"env.img", "env.img is an overlay file; use `condatainer inspect env.img`"},
		{"other*", "other*: '*' is not allowed in a name"},
	} {
		if err := runShow(showCmd, []string{tc.arg}); err == nil || err.Error() != tc.want {
			t.Errorf("show %s: %v, want %q", tc.arg, err, tc.want)
		}
	}
}

// A package lists every version. A version shows itself alone.
func TestDisplayConda(t *testing.T) {
	pkg := conda.CondaSearchResult{Name: "tool", Channel: "lab", License: "MIT", Home: "https://tool.org",
		Versions: []string{"2.0rc1", "1.10", "1.9"}, Platforms: []string{"linux-64"}}
	installed := []string{"tool/1.9", "tool2/1.0"}
	for _, tc := range []struct {
		version    string
		want, omit []string
	}{
		{"", []string{"MIT", "https://tool.org", "lab", "tool/1.9", "Versions (3)", "2.0rc1, 1.10, 1.9"}, []string{"tool2", "Builds on"}},
		{"1.9", []string{"tool/1.9"}, []string{"Versions"}},
	} {
		out, err := captureStdout(t, func() error { return displayConda(pkg, tc.version, installed) })
		if err != nil {
			t.Fatal(err)
		}
		checkOutput(t, "tool "+tc.version, out, tc.want, tc.omit)
	}
	if err := displayConda(pkg, "3", nil); !errors.Is(err, conda.ErrNoRelease) {
		t.Errorf("a version not listed: %v", err)
	}
	pkg.Versions = nil
	out, err := captureStdout(t, func() error { return displayConda(pkg, "", nil) })
	if err != nil {
		t.Fatal(err)
	}
	checkOutput(t, "no version for this machine", out, []string{"Builds on:", "linux-64"}, []string{"Versions"})
}
