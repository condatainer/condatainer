package source

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const goodRecipe = `#!/bin/bash
#DESC: A tool
#TARGET: tool/1.0
mkdir -p "$CNT_BUILD_PREFIX/bin"
`

const goodHelper = `#!/bin/bash
#DESC: A helper
#PARAM: AUTH default=github values=github,microsoft desc='Provider'
echo hi
`

// tree writes files under a new folder, which is the working directory, and returns it.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	return root
}

func lines(r Result) []string {
	out := make([]string, len(r.Findings))
	for i, f := range r.Findings {
		out[i] = f.String()
	}
	return out
}

// A source root is read as recipes and helpers, and a clean one has no finding.
func TestLintCleanSource(t *testing.T) {
	tree(t, map[string]string{
		"recipes/tool/1.0":           goodRecipe,
		"recipes/README.md":          "# not a recipe",
		"helpers/jupyter":            goodHelper,
		"helpers/notes/nested.sh":    "not read",
		"recipes/deep/er/tool/2.0.0": strings.Replace(goodRecipe, "tool/1.0", "deep/er/tool/2.0.0", 1),
	})
	res, err := Lint([]string{"."}, "", LevelRetired)
	if err != nil {
		t.Fatal(err)
	}
	if res.Checked != 3 || len(res.Findings) != 0 {
		t.Errorf("checked %d, findings %v", res.Checked, lines(res))
	}
}

// A problem names the file, the line and the header, and a list out of its sort= order is one too.
func TestLintReportsEachProblem(t *testing.T) {
	tree(t, map[string]string{
		"recipes/tool/1.0": "#!/bin/bash\n#DESC: A tool\n#NOPE: x\n" + `mkdir "$CNT_BUILD_PREFIX"` + "\n",
		"recipes/star-template": `#!/bin/bash
#DESC: STAR
#TARGET: star/{{v}}
#PH: v values=2.7.9a,2.7.11b sort=down
echo "$CNT_BUILD_PREFIX"
`,
		"helpers/h": "#!/bin/bash\n#DESC: H\n#PARAM: P values=b,a sort=up desc=x\n#SLOT: r choices=r/4.4.3,r/4.5.1 sort=down\n",
	})
	res, err := Lint([]string{"."}, "", LevelRetired)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"helpers/h:3: error: #PARAM: values= is not in sort=up order: a follows b",
		"helpers/h:4: error: #SLOT: choices= is not in sort=down order: r/4.5.1 follows r/4.4.3",
		"recipes/star-template:4: error: #PH: values= is not in sort=down order: 2.7.11b follows 2.7.9a",
	}
	got := lines(res)
	for _, w := range want {
		if !containsLine(got, w) {
			t.Errorf("missing %q in %v", w, got)
		}
	}
	if !containsLine(got, "recipes/tool/1.0:3: error: #NOPE:") {
		t.Errorf("an unknown header is not reported: %v", got)
	}
	if res.Errors() != len(res.Findings) {
		t.Errorf("errors = %d of %d findings", res.Errors(), len(res.Findings))
	}
}

func containsLine(lines []string, prefix string) bool {
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			return true
		}
	}
	return false
}

// A script recipe that never reads $CNT_BUILD_PREFIX is a finding of the whole file.
func TestLintRefusesAnUnbuildableRecipe(t *testing.T) {
	tree(t, map[string]string{"recipes/tool/1.0": "#!/bin/bash\n#DESC: A tool\necho hi\n"})
	res, err := Lint([]string{"."}, "", LevelRetired)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Findings) != 1 || res.Findings[0].Line != 0 || !strings.HasPrefix(res.Findings[0].String(), "recipes/tool/1.0: error: the script never reads $CNT_BUILD_PREFIX") {
		t.Errorf("findings = %v", lines(res))
	}
}

// A helper or a run script whose first line its command refuses is a finding of that line.
func TestLintReportsAFirstLine(t *testing.T) {
	tree(t, map[string]string{
		"helpers/env":    "#!/usr/bin/env bash\n#DESC: H\n",
		"helpers/none":   "#DESC: H\n",
		"helpers/sh":     "#!/bin/sh\n#DESC: H\n",
		"scripts/run.sh": "#DEP: samtools/1.20\necho hi\n",
	})
	check := func(path string, kind Kind, want ...string) {
		res, err := Lint([]string{path}, kind, LevelRetired)
		if err != nil {
			t.Fatal(err)
		}
		if got := lines(res); !slices.EqualFunc(got, want, strings.HasPrefix) {
			t.Errorf("%s: findings = %q, want prefixes %q", path, got, want)
		}
	}
	check(".", "", "helpers/none:1: error: first line must be", "helpers/sh:1: error: first line must be")
	check("scripts/run.sh", KindRun, "scripts/run.sh:1: error: first line must be")
}

// A build runs a script recipe with bash, so a #! line that names another program is warned about. A recipe needs no such line.
func TestLintWarnsOfARecipeNotForBash(t *testing.T) {
	files := map[string]string{"recipes/os/d.def": "#!/bin/sh\nBootstrap: docker\n"}
	for name, first := range map[string]string{
		"none": "", "bash": "#!/bin/bash -e\n", "env": "#!/usr/bin/env bash\n", "split": "#!/usr/bin/env -S bash -e\r\n",
		"python": "#!/usr/bin/env python3\n", "sh": "#!/bin/sh\n",
	} {
		files["recipes/"+name+"/1.0"] = first + "echo \"$CNT_BUILD_PREFIX\"\n"
	}
	tree(t, files)
	res, err := Lint([]string{"."}, "", LevelRetired)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"recipes/python/1.0:1: warning: a build runs this script with bash, whatever #!/usr/bin/env python3 says",
		"recipes/sh/1.0:1: warning: a build runs this script with bash, whatever #!/bin/sh says",
	}
	if got := lines(res); !slices.Equal(got, want) {
		t.Errorf("findings = %q, want %q", got, want)
	}
}

// Two recipes that build one module are reported at the second, naming the first.
func TestLintReportsAModuleBuiltTwice(t *testing.T) {
	tree(t, map[string]string{
		"recipes/a/1.0": goodRecipe,
		"recipes/b/1.0": strings.Replace(goodRecipe, "#TARGET: tool/1.0", "#TARGET: tool/1.0", 1),
	})
	res, err := Lint([]string{"."}, "", LevelRetired)
	if err != nil {
		t.Fatal(err)
	}
	got := lines(res)
	if len(got) != 1 || !strings.HasPrefix(got[0], "recipes/b/1.0:3: error: #TARGET: module tool/1.0 is also built by recipes/a/1.0") {
		t.Errorf("findings = %v", got)
	}
}

// A module name no registry tag can hold is reported, whether a listed value or the path makes it so. 103 characters is the most that fits, with each / counted twice.
func TestLintReportsAModuleNoTagHolds(t *testing.T) {
	template := func(name, values string) string {
		return "#!/bin/bash\n#TARGET: " + name + "/{{v}}\n#PH: v values=" + values + "\necho \"$CNT_BUILD_PREFIX\"\n"
	}
	// tool/<97> is 103 characters as a tag and fits. Each of the others is one over, or holds a part no tag takes.
	path, def := strings.Repeat("b", 101)+"/x", "os/"+strings.Repeat("c", 100)
	long := strings.Repeat("1", 98)
	tree(t, map[string]string{
		"recipes/fits":            template("tool", "1.0,"+long[1:]),
		"recipes/long":            template("talk", "1.0,"+long),
		"recipes/odd":             template("odd", "1.0.0.0,2__0"),
		"recipes/" + path:         "#!/bin/bash\necho \"$CNT_BUILD_PREFIX\"\n",
		"recipes/" + def + ".def": "Bootstrap: docker\n",
	})
	res, err := Lint([]string{"."}, "", LevelRetired)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"recipes/" + path + ": error: " + path + " does not fit an OCI tag",
		"recipes/long:2: error: #TARGET: talk/" + long + " does not fit an OCI tag",
		`recipes/odd:2: error: #TARGET: name segment "2__0" of "odd/2__0" does not fit a registry tag`,
		"recipes/" + def + ".def: error: " + def + " does not fit an OCI tag",
	}
	got := lines(res)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.EqualFunc(got, want, strings.HasPrefix) {
		t.Errorf("findings = %q, want prefixes %q", got, want)
	}
}

// A folder or a file has its kind from the path as it is typed: a recipes folder or a helpers folder in it. Anything else needs --kind.
func TestLintKindFromLocation(t *testing.T) {
	root := tree(t, map[string]string{
		"recipes/tool/1.0": goodRecipe,
		"helpers/h":        goodHelper,
		"scripts/run.sh":   "#!/bin/bash\n#DEP: samtools/1.20\necho hi\n",
	})
	for _, path := range []string{"recipes/tool", "recipes/tool/1.0", "helpers", "helpers/h"} {
		if res, err := Lint([]string{path}, "", LevelRetired); err != nil || res.Checked == 0 || len(res.Findings) != 0 {
			t.Errorf("Lint(%s) = %+v, %v", path, res, err)
		}
	}
	if _, err := Lint([]string{"scripts/run.sh"}, "", LevelRetired); !errors.Is(err, ErrNeedsKind) {
		t.Errorf("a file outside both folders: error = %v, want ErrNeedsKind", err)
	}
	if _, err := Lint([]string{"scripts"}, "", LevelRetired); !errors.Is(err, ErrNoSource) {
		t.Errorf("a folder with no source: error = %v, want ErrNoSource", err)
	}
	res, err := Lint([]string{filepath.Join(root, "scripts")}, KindRun, LevelRetired)
	if err != nil || res.Checked != 1 {
		t.Errorf("Lint(scripts, run) = %+v, %v", res, err)
	}
	if res, err := Lint([]string{"scripts/run.sh"}, KindRun, LevelRetired); err != nil || len(res.Findings) != 0 {
		t.Errorf("a run script with --kind run = %+v, %v", res, err)
	}
}

func TestParseKind(t *testing.T) {
	for _, ok := range []string{"", "build", "run", "helper"} {
		if k, err := ParseKind(ok); err != nil || string(k) != ok {
			t.Errorf("ParseKind(%q) = %q, %v", ok, k, err)
		}
	}
	if _, err := ParseKind("recipe"); !errors.Is(err, ErrKind) {
		t.Errorf("ParseKind(recipe) error = %v, want ErrKind", err)
	}
}

// Only the typed path counts. Inside recipes/ a bare name has no folder in it, and a source below a folder named recipes is not taken for a recipe.
func TestLintKindIgnoresTheFoldersAboveThePath(t *testing.T) {
	root := tree(t, map[string]string{
		"recipes/src/recipes/tool/1.0": goodRecipe,
		"recipes/src/other/x":          goodRecipe,
	})
	t.Chdir(filepath.Join(root, "recipes", "src", "recipes"))
	if _, err := Lint([]string{"tool/1.0"}, "", LevelRetired); !errors.Is(err, ErrNeedsKind) {
		t.Errorf("a bare path inside recipes/: error = %v, want ErrNeedsKind", err)
	}
	if _, err := Lint([]string{"tool"}, "", LevelRetired); !errors.Is(err, ErrNoSource) {
		t.Errorf("a bare folder inside recipes/: error = %v, want ErrNoSource", err)
	}
	if res, err := Lint([]string{"../recipes/tool/1.0"}, "", LevelRetired); err != nil || res.Checked != 1 {
		t.Errorf("a typed path with recipes in it = %+v, %v", res, err)
	}
	t.Chdir(filepath.Join(root, "recipes", "src"))
	if _, err := Lint([]string{"other/x"}, "", LevelRetired); !errors.Is(err, ErrNeedsKind) {
		t.Errorf("a file in a source below a recipes folder: error = %v, want ErrNeedsKind", err)
	}
	if res, err := Lint([]string{filepath.Join(root, "recipes", "src", "recipes", "tool")}, "", LevelRetired); err != nil || res.Checked != 1 {
		t.Errorf("an absolute path with recipes in it = %+v, %v", res, err)
	}
}

// A #DEP: outside a data recipe is reported where the file gives its type, and a note that ends in a backslash over a comment is warned about.
func TestLintReportsADepAndALostWrap(t *testing.T) {
	const dep = "#!/bin/bash\n#DEP: zlib/1.3\necho \"$CNT_BUILD_PREFIX\"\n"
	tree(t, map[string]string{
		"recipes/tool/1.0":     dep,
		"recipes/a/b/1.0":      dep,
		"recipes/os/base.def":  "#DEP: zlib/1.3\nBootstrap: docker\n",
		"recipes/wrap/1.0":     "#!/bin/bash\n#DESC: x ## why \\\n#   more\necho \"$CNT_BUILD_PREFIX\"\n",
		"loose/by-its-name.sh": dep,
	})
	res, err := Lint([]string{"."}, "", LevelRetired)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"recipes/os/base.def:1: error: #DEP: os/base is type os and may not declare #DEP: (zlib/1.3); only data has build dependencies",
		"recipes/tool/1.0:2: error: #DEP: tool/1.0 is type app and may not declare #DEP: (zlib/1.3); only data has build dependencies",
		`recipes/wrap/1.0:2: warning: #DESC: a \ after ## does not wrap, so line 3 is read as a comment`,
	}
	if got := lines(res); !slices.Equal(got, want) {
		t.Errorf("findings = %q, want %q", got, want)
	}

	res, err = Lint([]string{"loose/by-its-name.sh"}, KindBuild, LevelRetired)
	if err != nil || len(res.Findings) != 0 {
		t.Errorf("a file named on its own: %v, %v; its type is the build's to decide", lines(res), err)
	}
}
