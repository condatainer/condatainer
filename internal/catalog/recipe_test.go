package catalog

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
)

const starRecipe = `#!/usr/bin/env bash
# Build a STAR index. This comment must not end the header block.
#DESC:STAR {star_version} index for GENCODE {gencode_version}
#URL:https://github.com/alexdobin/STAR

#TARGET:grch38/star/{star_version}/gencode{gencode_version}-{read_length}
#PH: star_version values=2.7.11b,2.7.11a,2.7.9a
#PH: gencode_version values=47-49
#PH: read_length values=101,151,*

#DEP:star/{star_version}
#DEP:samtools/1.23.1 min=1.10
#ENV: STAR_INDEX value={prefix}/index desc='pass to --genomeDir'

#SBATCH --cpus-per-task=8
#SBATCH --mem=64G

set -euo pipefail
cat > "$CNT_BUILD_TMPDIR/job.sh" <<'EOF'
#SBATCH --this-is-not-a-directive
#DEP:not/a/dep
EOF
STAR --runThreadN "$NCPU" --genomeDir "$CNT_BUILD_PREFIX/index"
`

func parse(t *testing.T, path, body string) *Recipe {
	t.Helper()
	r, err := ParseRecipe(path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("ParseRecipe(%q): %v", path, err)
	}
	return r
}

func TestParseRecipe(t *testing.T) {
	r := parse(t, "grch38/star-gencode", starRecipe)

	if r.Name != "grch38/star-gencode" || r.Path != "grch38/star-gencode" {
		t.Errorf("name/path = %q/%q", r.Name, r.Path)
	}
	if r.Type != artifact.TypeData {
		t.Errorf("Type = %q, want data (from the target's slash count)", r.Type)
	}
	if !r.IsTemplate {
		t.Error("IsTemplate = false")
	}
	if r.Description != "STAR {star_version} index for GENCODE {gencode_version}" {
		t.Errorf("Description = %q", r.Description)
	}
	if r.URL != "https://github.com/alexdobin/STAR" {
		t.Errorf("URL = %q", r.URL)
	}

	wantDeps := []string{"star/{star_version}", "samtools/1.23.1 min=1.10"}
	if !slices.Equal(r.Deps, wantDeps) {
		t.Errorf("Deps = %v, want %v", r.Deps, wantDeps)
	}
	wantDirectives := []string{"#SBATCH --cpus-per-task=8", "#SBATCH --mem=64G"}
	if !slices.Equal(r.Directives, wantDirectives) {
		t.Errorf("Directives = %v, want %v", r.Directives, wantDirectives)
	}

	if len(r.Env) != 1 || r.Env[0].Key != "STAR_INDEX" || r.Env[0].Note != "pass to --genomeDir" {
		t.Fatalf("Env = %+v", r.Env)
	}
	if got := r.Env[0].Value(nil); got != "{prefix}/index" {
		t.Errorf("Env value = %q, want the token intact", got)
	}
}

// Only the header block declares. A recipe that writes a job script in a heredoc
// declares nothing of that script's, and a key after the first command is ignored.
func TestParseRecipeReadsTheHeaderOnly(t *testing.T) {
	r := parse(t, "grch38/star-gencode", starRecipe)
	if slices.Contains(r.Deps, "not/a/dep") {
		t.Errorf("Deps = %v, want the heredoc's #DEP: ignored", r.Deps)
	}
	if slices.Contains(r.Directives, "#SBATCH --this-is-not-a-directive") {
		t.Errorf("Directives = %v, want the heredoc's #SBATCH ignored", r.Directives)
	}

	below := parse(t, "x/y", "#DESC:kept\nBootstrap: docker\n#URL:below\n")
	if below.Description != "kept" || below.URL != "" {
		t.Errorf("description=%q url=%q, want only the header read", below.Description, below.URL)
	}

	// A .def has no shebang and needs no exception.
	def := parse(t, "ubuntu24/base.def", "#DESC:base\n\nBootstrap: docker\n")
	if def.Name != "ubuntu24/base" || def.Type != artifact.TypeOS || def.Description != "base" {
		t.Errorf("def = %q/%q/%q", def.Name, def.Type, def.Description)
	}
}

// A directive carries colons in its value, so it is matched by prefix rather
// than cut on the first colon like an annotation.
func TestDirectivesAreNotAnnotations(t *testing.T) {
	recipe, err := ParseRecipe("x/1.0", strings.NewReader("#SBATCH --time=01:00:00\n#DEP: star/2.7\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(recipe.Directives) != 1 || recipe.Directives[0] != "#SBATCH --time=01:00:00" {
		t.Errorf("directives = %#v", recipe.Directives)
	}
	if len(recipe.Deps) != 1 || recipe.Deps[0] != "star/2.7" {
		t.Errorf("deps = %#v", recipe.Deps)
	}
}

// Nothing that only describes a recipe may reach a key. Every header item that
// should is carried by its own record line instead, so the preimage has to be
// blind to all of them — including the ones tooling rewrites unprompted.
func TestRecipePreimageIgnoresDescription(t *testing.T) {
	preimage := func(text string) string { return string(utils.StripComments([]byte(text))) }
	base := preimage(starRecipe)

	cosmetic := map[string]string{
		"a #PH: menu autoupdate grew": strings.Replace(starRecipe,
			"#PH: star_version values=2.7.11b,2.7.11a,2.7.9a",
			"#PH: star_version values=2.7.12,2.7.11b,2.7.11a,2.7.9a", 1),
		"a reworded #DESC:": strings.Replace(starRecipe,
			"#DESC:STAR {star_version} index", "#DESC:STAR {star_version} genome index", 1),
		"a changed directive": strings.Replace(starRecipe,
			"#SBATCH --mem=64G", "#SBATCH --mem=128G", 1),
		"a reworded body comment": strings.Replace(starRecipe,
			"# Build a STAR index. This comment must not end the header block.",
			"# Builds the index.", 1),
	}
	for what, edited := range cosmetic {
		if edited == starRecipe {
			t.Fatalf("%s: the fixture did not change", what)
		}
		if got := preimage(edited); got != base {
			t.Errorf("%s moved the preimage:\n%q\nvs\n%q", what, got, base)
		}
	}

	if preimage(strings.Replace(starRecipe, "--runThreadN", "--runThreadN 1 --sjdbOverhang", 1)) == base {
		t.Error("a code change did not move the preimage")
	}
}

func TestParseRecipeRedistribution(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		license string
		want    *bool
	}{
		{"absent", "#!/bin/bash\n", "", nil},
		{"declared yes", "#!/bin/bash\n#LICENSE: MIT\n#REDISTRIBUTE: yes\n", "MIT", boolp(true)},
		{"declared no", "#!/bin/bash\n#REDISTRIBUTE: no\n", "", boolp(false)},
		{"case is not load-bearing", "#!/bin/bash\n#REDISTRIBUTE: Yes\n", "", boolp(true)},
		// Kept verbatim: a compound expression is documentation, not something
		// anything parses to derive permission from.
		{"compound licence", "#!/bin/bash\n#LICENSE: GPL-3.0-or-later AND LicenseRef-Vendor\n",
			"GPL-3.0-or-later AND LicenseRef-Vendor", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, err := ParseRecipe("recipes/x/1.0", strings.NewReader(tt.body))
			if err != nil {
				t.Fatalf("ParseRecipe: %v", err)
			}
			if rec.License != tt.license {
				t.Errorf("License = %q, want %q", rec.License, tt.license)
			}
			got := rec.Redistributable()
			switch {
			case tt.want == nil && got != nil:
				t.Errorf("Redistributable() = %v, want nil", *got)
			case tt.want != nil && got == nil:
				t.Errorf("Redistributable() = nil, want %v", *tt.want)
			case tt.want != nil && *got != *tt.want:
				t.Errorf("Redistributable() = %v, want %v", *got, *tt.want)
			}
		})
	}
}

// A typo must not read as "unanswered", which would fall back to the type
// default and publish the artifact the author was holding back.
func TestParseRecipeRefusesUnknownRedistribute(t *testing.T) {
	_, err := ParseRecipe("recipes/x/1.0", strings.NewReader("#!/bin/bash\n#REDISTRIBUTE: maybe\n"))
	if !errors.Is(err, ErrInvalidRecipe) || !strings.Contains(err.Error(), "maybe") {
		t.Errorf("err = %v, want ErrInvalidRecipe naming the value", err)
	}
	for _, ok := range []string{"yes", "no"} {
		parse(t, "recipes/x/1.0", "#!/bin/bash\n#REDISTRIBUTE: "+ok+"\n")
	}
}

// Both headers are whole-line comments, and RecipeDigest hashes StripComments —
// so annotating an existing recipe must not move a single key.
func TestRedistributionHeadersLeaveTheDigestAlone(t *testing.T) {
	plain := []byte("#!/bin/bash\nmake install\n")
	annotated := []byte("#!/bin/bash\n#LICENSE: MIT\n#REDISTRIBUTE: yes\nmake install\n")
	if a, b := string(utils.StripComments(plain)), string(utils.StripComments(annotated)); a != b {
		t.Errorf("StripComments differs after annotating:\n%q\n%q", a, b)
	}
}

func boolp(b bool) *bool { return &b }

func TestParseRecipeJoinsAContinuedLine(t *testing.T) {
	r, err := ParseRecipe("recipes/x/1.0", strings.NewReader("#!/bin/bash\n#DESC: a long \\\n#   description\n#DEP: a/1\n"))
	if err != nil || r.Description != "a long description" || len(r.Deps) != 1 {
		t.Errorf("ParseRecipe = %#v, %v", r, err)
	}
}

// A backslash with no comment line after it is refused, naming the line, not read as part of the value.
func TestParseRecipeRefusesABrokenContinuation(t *testing.T) {
	_, err := ParseRecipe("recipes/x/1.0", strings.NewReader("#!/bin/bash\n#DESC: a \\\nmake\n"))
	if !errors.Is(err, ErrInvalidRecipe) || !errors.Is(err, notation.ErrContinuation) || !strings.Contains(err.Error(), "line 2") {
		t.Errorf("err = %v, want ErrInvalidRecipe and ErrContinuation on line 2", err)
	}
}

// min= is the one option a recipe's #DEP: takes, and it is the floor of the range.
func TestParseRecipeReadsADepFloor(t *testing.T) {
	r, err := ParseRecipe("recipes/x/1.0", strings.NewReader("#!/bin/bash\n#DEP: samtools min=1.10\n"))
	if err != nil || !slices.Equal(r.Deps, []string{"samtools min=1.10"}) {
		t.Errorf("Deps = %v, err = %v", r.Deps, err)
	}
}

// A #DEP: name and its min= follow the character rule, and a break is refused on its line.
func TestParseRecipeRefusesAnInvalidDepName(t *testing.T) {
	for _, text := range []string{"#DEP: samtools/1.25>=1.10\n", "#DEP: samtools=1.25\n", "#DEP: samtools min=1.10>\n"} {
		_, err := ParseRecipe("recipes/x/1.0", strings.NewReader("#!/bin/bash\n"+text))
		if !errors.Is(err, ErrInvalidRecipe) || !errors.Is(err, utils.ErrInvalidName) || !strings.Contains(err.Error(), "line 2") {
			t.Errorf("%q: err = %v, want ErrInvalidName on line 2", text, err)
		}
	}
}

func TestParseRecipeRefusesDepOptions(t *testing.T) {
	for _, text := range []string{"#DEP: star optional=true\n", "#DEP: star colour=red\n", "#DEP: star min=1 min=2\n"} {
		_, err := ParseRecipe("recipes/x/1.0", strings.NewReader("#!/bin/bash\n"+text))
		if !errors.Is(err, ErrInvalidRecipe) {
			t.Errorf("%q: err = %v, want ErrInvalidRecipe", text, err)
		}
	}
}

// #PH: keeps its values in the order written, expands a range as written, and records default= and sort=, whose order it does not check.
func TestParseRecipeReadsAnAxis(t *testing.T) {
	r, err := ParseRecipe("recipes/tool-template", strings.NewReader("#!/bin/bash\n#PH: v values=2.1,10.0,3-1,* default=10.0 sort=down\n#TARGET: tool/{v}\n"))
	if err != nil {
		t.Fatal(err)
	}
	seen := r.Entry.ForArch("amd64")
	if want := []string{"2.1", "10.0", "3", "2", "1", "*"}; !slices.Equal(seen.PH["v"], want) {
		t.Errorf("PH[v] = %v, want %v", seen.PH["v"], want)
	}
	if seen.PHDefault["v"] != "10.0" {
		t.Errorf("PHDefault[v] = %q, want 10.0", seen.PHDefault["v"])
	}
	if got := r.Axes["v"][0].Sort; got != notation.SortDown {
		t.Errorf("Sort = %q, want desc", got)
	}
}

// A #PH: line that breaks a rule of its own is refused on its line.
func TestParseRecipeRefusesABadAxis(t *testing.T) {
	for text, want := range map[string]string{
		"#PH: prefix values=1\n":             "filled when the image is loaded",
		"#PH: v\n":                           "values= is required",
		"#PH: Version values=1\n":            "not an axis name",
		"#PH: v values=1,2 default=3\n":      "default=3 is not one of the values",
		"#PH: v values=1\n#PH: v values=2\n": "declared on line 2 too",
		"#PH: v values=1.0>\n":               "'>' is not allowed",
		"#PH: v values=1|2\n":                "'|' is not allowed",
		"#PH: v values=1,1\n":                "twice",
		"#PH: v values=1 colour=red\n":       "colour",
		"#PH: v values=1 sort=newest\n":      "the values are up and down",
	} {
		_, err := ParseRecipe("recipes/tool-template", strings.NewReader("#!/bin/bash\n"+text+"#TARGET: tool/{v}\n"))
		if !errors.Is(err, ErrInvalidRecipe) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want ErrInvalidRecipe containing %q", text, err, want)
		}
	}
}

// perArchTemplate offers 10.1.0 on amd64 only, and 12.0.1 on both machines.
const perArchTemplate = `#!/bin/bash
#TARGET: tool/{version}
#SOURCE: pkg arch=amd64 url=https://example.org/tool-{version}-x86_64.tar.gz
#SOURCE: pkg arch=arm64 url=https://example.org/tool-{version}-aarch64.tar.gz
#PH: version arch=amd64 values=12.0.1,10.1.0 default=10.1.0
#PH: version arch=arm64 values=12.0.1
`

// A #PH: with arch= keeps a list and a default= for each machine, and a machine sees its own.
func TestParseRecipeReadsAnAxisPerArch(t *testing.T) {
	r, err := ParseRecipe("recipes/tool-template", strings.NewReader(perArchTemplate))
	if err != nil {
		t.Fatal(err)
	}
	if !r.IsTemplate || len(r.Axes["version"]) != 2 {
		t.Errorf("IsTemplate = %v, Axes = %+v; want a template with a line per machine", r.IsTemplate, r.Axes)
	}
	amd, arm := r.Entry.ForArch("amd64"), r.Entry.ForArch("arm64")
	if !slices.Equal(amd.PH["version"], []string{"12.0.1", "10.1.0"}) || amd.PHDefault["version"] != "10.1.0" {
		t.Errorf("amd64 sees %v default %q", amd.PH["version"], amd.PHDefault["version"])
	}
	if !slices.Equal(arm.PH["version"], []string{"12.0.1"}) || arm.PHDefault["version"] != "" {
		t.Errorf("arm64 sees %v default %q", arm.PH["version"], arm.PHDefault["version"])
	}
}

// noarch is the content, and arch= on #PH: is which machines can build a version, so a noarch recipe takes a list per machine and stays noarch.
func TestParseRecipeReadsAnAxisPerArchOnNoarch(t *testing.T) {
	text := "#!/bin/bash\n#TARGET: tool/{v}\n#SOURCE: jar arch=noarch url=https://example.org/tool-{v}.jar\n#PH: v arch=amd64 values=2,1\n#PH: v arch=arm64 values=1\n"
	r, err := ParseRecipe("recipes/tool-template", strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	if !r.Noarch() || !slices.Equal(r.Entry.ForArch("arm64").PH["v"], []string{"1"}) {
		t.Errorf("Arch = %v, arm64 sees %v; want noarch, with arm64 offered 1 only", r.Arch, r.Entry.ForArch("arm64").PH["v"])
	}
}

// An axis repeats only for other machines, and its arch= lines cover exactly the machines the recipe builds for.
func TestParseRecipeRefusesABadAxisPerArch(t *testing.T) {
	both := "#SOURCE: pkg arch=amd64,arm64 url=https://example.org/tool.tar.gz\n"
	for text, want := range map[string]string{
		both + "#PH: v arch=noarch values=1\n":                                                      "written without arch=",
		both + "#PH: v values=1\n#PH: v arch=amd64 values=2\n":                                      "stands alone",
		both + "#PH: v arch=amd64,arm64 values=1\n#PH: v arch=amd64 values=2\n":                     "declared for amd64 on line 3 too",
		"#SOURCE: pkg arch=amd64 url=https://example.org/tool.tar.gz\n#PH: v arch=arm64 values=1\n": "no #SOURCE: line builds for it",
		"#PH: v arch=amd64,arm64 values=1\n#PH: w arch=amd64 values=1\n":                            "w has no line for arm64, which another #PH: line is written for",
		both + "#PH: v arch=amd64 values=1\n":                                                       "has no line for arm64",
		"#SOURCE: jar arch=noarch url=https://example.org/tool.jar\n#PH: v arch=amd64 values=1\n":   "has no line for arm64",
	} {
		_, err := ParseRecipe("recipes/tool-template", strings.NewReader("#!/bin/bash\n"+text+"#TARGET: tool/{v}\n"))
		if !errors.Is(err, ErrInvalidRecipe) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want ErrInvalidRecipe containing %q", text, err, want)
		}
	}
}

// Without #SOURCE: lines, the #PH: lines written with arch= decide where the recipe builds.
func TestParseRecipeTakesItsArchFromPHWithoutSources(t *testing.T) {
	for text, want := range map[string][]Arch{
		"#PH: v values=1\n": nil,
		"#PH: v arch=amd64 values=2,1\n#PH: v arch=arm64 values=1\n":           {ArchAMD64, ArchARM64},
		"#PH: v arch=amd64 values=1\n":                                         {ArchAMD64},
		"#TARGET: tool/{v}/{w}\n#PH: v arch=amd64 values=1\n#PH: w values=x\n": {ArchAMD64},
	} {
		if !strings.Contains(text, "#TARGET:") {
			text += "#TARGET: tool/{v}\n"
		}
		r, err := ParseRecipe("recipes/tool-template", strings.NewReader("#!/bin/bash\n"+text))
		if err != nil {
			t.Errorf("%q: %v", text, err)
			continue
		}
		if !slices.Equal(r.Arch, want) {
			t.Errorf("%q: Arch = %v, want %v", text, r.Arch, want)
		}
	}
}

// #TEST: lines accumulate in order and keep their shell quoting. A template fills its placeholders in them.
func TestParseRecipeReadsTests(t *testing.T) {
	r, err := ParseRecipe("recipes/tool-template", strings.NewReader("#!/bin/bash\n#TARGET: tool/{v}\n#PH: v values=1.0\n"+
		"#TEST: tool --version | grep -q '{v}'\n#TEST: test -x \"$CNT_BUILD_PREFIX/bin/tool\"\necho build\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"tool --version | grep -q '{v}'", `test -x "$CNT_BUILD_PREFIX/bin/tool"`}
	if !slices.Equal(r.Tests, want) {
		t.Errorf("Tests = %q, want %q", r.Tests, want)
	}
	out, err := Expand(r, map[string]string{"v": "1.0"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Tests[0] != "tool --version | grep -q '1.0'" || !strings.Contains(r.Tests[0], "{v}") {
		t.Errorf("expanded %q from %q, want the placeholder filled in the copy only", out.Tests[0], r.Tests[0])
	}
	if _, err := ParseRecipe("recipes/tool/1.0", strings.NewReader("#TEST:\n")); !errors.Is(err, ErrInvalidRecipe) || !strings.Contains(err.Error(), "test command is required") {
		t.Errorf("an empty #TEST: = %v, want refused", err)
	}
}

// Every {name} in a header is a #PH: axis, and {prefix} goes only in an #ENV: value.
// A ${name} for an axis is refused anywhere, since the fill would change it.
func TestParseRecipeChecksTokens(t *testing.T) {
	template := "#!/bin/bash\n#TARGET: tool/{v}\n#PH: v values=1.0\n"
	for text, want := range map[string]string{
		"#TEST: tool --version | grep -q {release}\n":  "#TEST on line 4: uses {release}, which no #PH: declares",
		"#DEP: other/{release}\n":                      "#DEP on line 4: uses {release}",
		"#DESC: tool {release}\n":                      "#DESC on line 4: uses {release}",
		"#TEST: test -d {prefix}/bin\n":                "read $CNT_BUILD_PREFIX",
		"echo \"${v}\"\n":                              "line 4: ${v} is a shell variable",
		"#TEST: test -d \"${CNT_BUILD_PREFIX}/bin\"\n": "",
		"#ENV: TOOL_HOME value={prefix}/share\n":       "",
		"#DESC: tool {v}\n#TEST: tool | grep -q {v}\n": "",
		"echo \"$v ${HOME}\"\n":                        "",
	} {
		_, err := ParseRecipe("recipes/tool-template", strings.NewReader(template+text+"echo build\n"))
		if want == "" && err != nil || want != "" && (!errors.Is(err, ErrInvalidRecipe) || !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: err = %v, want %q", text, err, want)
		}
	}
}

// #ENV: is a declaration: the variable, value= and an optional desc=. A value with blanks is quoted.
func TestParseRecipeReadsEnv(t *testing.T) {
	r := parse(t, "recipes/tool-template", "#!/bin/bash\n#TARGET: tool/{v}\n#PH: v values=1.0\n"+
		"#ENV: TOOL_HOME value={prefix}/share desc='tool {v} data'\n#ENV: TOOL_MSG value='hello world'\necho build\n")
	if len(r.Env) != 2 || r.Env[0].Key != "TOOL_HOME" || r.Env[0].Value(nil) != "{prefix}/share" || r.Env[0].Note != "tool {v} data" {
		t.Fatalf("Env = %+v", r.Env)
	}
	if r.Env[1].Value(nil) != "hello world" || r.Env[1].Note != "" {
		t.Errorf("Env[1] = %+v, want the quoted value and no description", r.Env[1])
	}
	for text, want := range map[string]string{
		"#ENV: TOOL_HOME={prefix}\n":                         "not a variable name",
		"#ENV: 1TOOL value=x\n":                              "not a variable name",
		"#ENV: TOOL_HOME desc=x\n":                           "value= is required",
		"#ENV: TOOL_HOME value=a\n#ENV: TOOL_HOME value=b\n": "set on line 2 too",
		"#ENV: TOOL_HOME value=a note=b\n":                   "note",
	} {
		_, err := ParseRecipe("recipes/tool/1.0", strings.NewReader("#!/bin/bash\n"+text))
		if !errors.Is(err, ErrInvalidRecipe) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want ErrInvalidRecipe containing %q", text, err, want)
		}
	}
}

// A build recipe refuses every header it does not read, a header of another kind of file included, and passes over the ones another reader of the file reads.
func TestParseRecipeRefusesAHeaderItDoesNotRead(t *testing.T) {
	for _, key := range []string{"#DEPS: samtools/1.22", "#ARCH: amd64", "#INPUT: which release?", "#SLOT: genome", "#BIND: /a:/b"} {
		_, err := ParseRecipe("recipes/tool/1.0", strings.NewReader("#!/bin/bash\n"+key+"\necho build\n"))
		if !errors.Is(err, ErrInvalidRecipe) || !errors.Is(err, notation.ErrHeader) || !strings.Contains(err.Error(), "line 2") {
			t.Errorf("%q: err = %v, want refused on line 2", key, err)
		}
	}
	parse(t, "recipes/tool/1.0", "#!/bin/bash\n#NCPU: 4\n#MEM: 8G\n#TIME: 1h\n#GPU: a100\n#AUTOUPDATE: version source=npm query=x\necho build\n")

	_, err := ParseRecipe("recipes/tool/1.0", strings.NewReader("#!/bin/bash\n#DESC: one\n#DESC: two\n#DEPS: x\necho build\n"))
	if err == nil || !strings.Contains(err.Error(), "#DESC on line 3") || !strings.Contains(err.Error(), "#DEPS on line 4") {
		t.Errorf("err = %v, want the repeated #DESC: and the unknown #DEPS: both reported", err)
	}
}
