package recipe

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
)

const starRecipe = `#!/usr/bin/env bash
# Build a STAR index. This comment must not end the header block.
#DESC:STAR {{star_version}} index for GENCODE {{gencode_version}}
#URL:https://github.com/alexdobin/STAR

#TARGET:grch38/star/{{star_version}}/gencode{{gencode_version}}-{{read_length}}
#PH: star_version values=2.7.11b,2.7.11a,2.7.9a
#PH: gencode_version values=47..49
#PH: read_length values=101,151,*

#DEP:star/{{star_version}}
#DEP:samtools/1 min=1.10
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
	r, err := Parse(path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("Parse(%q): %v", path, err)
	}
	return r
}

func TestParse(t *testing.T) {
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
	if r.Description != "STAR {{star_version}} index for GENCODE {{gencode_version}}" {
		t.Errorf("Description = %q", r.Description)
	}
	if r.URL != "https://github.com/alexdobin/STAR" {
		t.Errorf("URL = %q", r.URL)
	}

	wantDeps := []string{"star/{{star_version}}", "samtools/1 min=1.10"}
	if !slices.Equal(r.Deps, wantDeps) {
		t.Errorf("Deps = %v, want %v", r.Deps, wantDeps)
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
func TestParseReadsTheHeaderOnly(t *testing.T) {
	r := parse(t, "grch38/star-gencode", starRecipe)
	if slices.Contains(r.Deps, "not/a/dep") {
		t.Errorf("Deps = %v, want the heredoc's #DEP: ignored", r.Deps)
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

// The resource headers are read as the recipe's Resources: one line each, with no condition. A native directive is not a header.
func TestParseReadsTheResources(t *testing.T) {
	r := parse(t, "x/1.0", "#SBATCH --time=01:00:00\n#NCPU: 8\n#MEM: 64G\n#DEP: star/2.7\n")
	if r.Resources.Ncpu.Value != 8 || r.Resources.Mem.Value != 64<<10 || r.Resources.Mem.Line != 3 || r.Resources.Time.Line != 0 {
		t.Errorf("resources = %+v", r.Resources)
	}
	if len(r.Deps) != 1 || r.Deps[0] != "star/2.7" {
		t.Errorf("deps = %#v", r.Deps)
	}
	for _, text := range []string{"#MEM: lots\n", "#MEM: 8G slot.genome=x\n", "#MEM: 8G\n#MEM: 9G\n", "#NAME: job\n"} {
		if _, err := Parse("x/1.0", strings.NewReader(text)); err == nil {
			t.Errorf("%q was read", text)
		}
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
			"#DESC:STAR {{star_version}} index", "#DESC:STAR {{star_version}} genome index", 1),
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

func TestParseRedistribution(t *testing.T) {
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
			rec, err := Parse("recipes/x/1.0", strings.NewReader(tt.body))
			if err != nil {
				t.Fatalf("Parse: %v", err)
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
func TestParseRefusesUnknownRedistribute(t *testing.T) {
	_, err := Parse("recipes/x/1.0", strings.NewReader("#!/bin/bash\n#REDISTRIBUTE: maybe\n"))
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "maybe") {
		t.Errorf("err = %v, want ErrInvalid naming the value", err)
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

func TestParseJoinsAContinuedLine(t *testing.T) {
	r, err := Parse("recipes/x/1.0", strings.NewReader("#!/bin/bash\n#DESC: a long \\\n#   description\n#DEP: a/1\n"))
	if err != nil || r.Description != "a long description" || len(r.Deps) != 1 {
		t.Errorf("Parse = %#v, %v", r, err)
	}
}

// A backslash with no comment line after it is refused, naming the line, not read as part of the value.
func TestParseRefusesABrokenContinuation(t *testing.T) {
	_, err := Parse("recipes/x/1.0", strings.NewReader("#!/bin/bash\n#DESC: a \\\nmake\n"))
	if !errors.Is(err, ErrInvalid) || !errors.Is(err, notation.ErrContinuation) || !strings.Contains(err.Error(), ":2: ") {
		t.Errorf("err = %v, want ErrInvalid and ErrContinuation on line 2", err)
	}
}

// min= and max= are the range of a recipe's #DEP:, and each must lie inside the version's family.
func TestParseReadsADepRange(t *testing.T) {
	r, err := Parse("recipes/x/1.0", strings.NewReader("#!/bin/bash\n#DEP: samtools/1 min=1.10 max=1.25\n"))
	if err != nil || !slices.Equal(r.Deps, []string{"samtools/1 min=1.10 max=1.25"}) {
		t.Errorf("Deps = %v, err = %v", r.Deps, err)
	}
	for text, want := range map[string]string{
		"#DEP: samtools/1.25 min=1.10\n":     "min=1.10 is outside samtools/1.25",
		"#DEP: samtools/1 max=2\n":           "max=2 is outside samtools/1",
		"#DEP: samtools min=1.30 max=1.25\n": "min=1.30 is above max=1.25",
	} {
		_, err := Parse("recipes/x/1.0", strings.NewReader("#!/bin/bash\n"+text))
		if !errors.Is(err, module.ErrDepRange) || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), ":2: ") {
			t.Errorf("%q: err = %v, want ErrDepRange %q on line 2", text, err, want)
		}
	}
	// A token version is chosen from #PH:, so a range on it is refused.
	_, err = Parse("recipes/x-template", strings.NewReader("#!/bin/bash\n#DEP: star/{{v}} min=2.7\n#PH: v values=2.7.11b\n#TARGET: x/{{v}}\n"))
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "{{v}} is filled from #PH:") || !strings.Contains(err.Error(), ":2: ") {
		t.Errorf("err = %v, want a range on {{v}} refused on line 2", err)
	}
}

// A #DEP: name and its bounds follow the character rule, and a break is refused on its line.
func TestParseRefusesAnInvalidDepName(t *testing.T) {
	for _, text := range []string{"#DEP: samtools/1.25>=1.10\n", "#DEP: samtools=1.25\n", "#DEP: samtools min=1.10>\n"} {
		_, err := Parse("recipes/x/1.0", strings.NewReader("#!/bin/bash\n"+text))
		if !errors.Is(err, ErrInvalid) || !errors.Is(err, module.ErrInvalidName) || !strings.Contains(err.Error(), ":2: ") {
			t.Errorf("%q: err = %v, want ErrInvalidName on line 2", text, err)
		}
	}
}

func TestParseRefusesDepOptions(t *testing.T) {
	for _, text := range []string{"#DEP: star optional=true\n", "#DEP: star colour=red\n", "#DEP: star min=1 min=2\n"} {
		_, err := Parse("recipes/x/1.0", strings.NewReader("#!/bin/bash\n"+text))
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: err = %v, want ErrInvalid", text, err)
		}
	}
}

// #TEST: lines accumulate in order and keep their shell quoting. A template fills its placeholders in them.
func TestParseReadsTests(t *testing.T) {
	r, err := Parse("recipes/tool-template", strings.NewReader("#!/bin/bash\n#TARGET: tool/{{v}}\n#PH: v values=1.0\n"+
		"#TEST: tool --version | grep -q '{{v}}'\n#TEST: test -x \"$CNT_BUILD_PREFIX/bin/tool\"\necho build\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"tool --version | grep -q '{{v}}'", `test -x "$CNT_BUILD_PREFIX/bin/tool"`}
	if !slices.Equal(r.Tests, want) {
		t.Errorf("Tests = %q, want %q", r.Tests, want)
	}
	out, err := Expand(r, map[string]string{"v": "1.0"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Tests[0] != "tool --version | grep -q '1.0'" || !strings.Contains(r.Tests[0], "{{v}}") {
		t.Errorf("expanded %q from %q, want the placeholder filled in the copy only", out.Tests[0], r.Tests[0])
	}
	if _, err := Parse("recipes/tool/1.0", strings.NewReader("#TEST:\n")); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "test command is required") {
		t.Errorf("an empty #TEST: = %v, want refused", err)
	}
}

// Every {{name}} in a header is a #PH: axis, and {prefix} goes only in an #ENV: value.
// A ${name} for an axis is refused anywhere, since the fill would change it.
func TestParseChecksTokens(t *testing.T) {
	template := "#!/bin/bash\n#TARGET: tool/{{v}}\n#PH: v values=1.0\n"
	for text, want := range map[string]string{
		"#TEST: tool --version | grep -q {{release}}\n":    "4: #TEST: uses {{release}}, which no #PH: or #VAR: declares",
		"#DEP: other/{{release}}\n":                        "4: #DEP: uses {{release}}",
		"#DESC: tool {{release}}\n":                        "4: #DESC: uses {{release}}",
		"#TEST: test -d {prefix}/bin\n":                    "read $CNT_BUILD_PREFIX",
		"#DESC: tool {v}\n":                                "4: #DESC: uses {v}; a placeholder is written {{v}}",
		"#DEP: other/{v}\n":                                "4: #DEP: uses {v}; a placeholder is written {{v}}",
		"echo \"${v} {v}\"\n":                              "",
		"#TEST: test -d \"${CNT_BUILD_PREFIX}/bin\"\n":     "",
		"#ENV: TOOL_HOME value={prefix}/share\n":           "",
		"#DESC: tool {{v}}\n#TEST: tool | grep -q {{v}}\n": "",
		"echo \"$v ${HOME}\"\n":                            "",
	} {
		_, err := Parse("recipes/tool-template", strings.NewReader(template+text+"echo build\n"))
		if want == "" && err != nil || want != "" && (!errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: err = %v, want %q", text, err, want)
		}
	}
}

// A build recipe refuses every header it does not read, a header of another kind of file included, and passes over the ones another reader of the file reads.
func TestParseRefusesAHeaderItDoesNotRead(t *testing.T) {
	for _, key := range []string{"#DEPS: samtools/1.22", "#ARCH: amd64", "#VALUE: which release?", "#SLOT: genome", "#BIND: /a:/b"} {
		_, err := Parse("recipes/tool/1.0", strings.NewReader("#!/bin/bash\n"+key+"\necho build\n"))
		if !errors.Is(err, ErrInvalid) || !errors.Is(err, notation.ErrHeader) || !strings.Contains(err.Error(), ":2: ") {
			t.Errorf("%q: err = %v, want refused on line 2", key, err)
		}
	}
	parse(t, "recipes/tool/1.0", "#!/bin/bash\n#NCPU: 4\n#MEM: 8G\n#TIME: 1h\n#GPU: a100\n#AUTOUPDATE: version source=npm query=x\necho build\n")

	_, err := Parse("recipes/tool/1.0", strings.NewReader("#!/bin/bash\n#DESC: one\n#DESC: two\n#DEPS: x\necho build\n"))
	if err == nil || !strings.Contains(err.Error(), "3: #DESC") || !strings.Contains(err.Error(), "4: #DEPS") {
		t.Errorf("err = %v, want the repeated #DESC: and the unknown #DEPS: both reported", err)
	}
}

func TestDeriveType(t *testing.T) {
	tests := []struct {
		name, target string
		isDef        bool
		declared     string
		want         artifact.Type
	}{
		{name: "ubuntu24/build-essential", isDef: true, want: artifact.TypeOS},
		{name: "ubuntu24/r", target: "ubuntu24/r/{{version}}", isDef: true, want: artifact.TypeOS},
		{name: "cellranger/9.0.1", want: artifact.TypeApp},
		{name: "cytoscape", want: artifact.TypeApp},
		{name: "grch38/genome/gencode", want: artifact.TypeData},
		// A template's kind comes from its target: one slash as a filename,
		// three as the module path it builds.
		{name: "grch38/star-gencode", target: "grch38/star/{{star_version}}/gencode{{gencode_version}}-{{read_length}}", want: artifact.TypeData},
		// #TYPE: overrides app/data only.
		{name: "cellranger/9.0.1", declared: "data", want: artifact.TypeData},
		{name: "grch38/genome/gencode", declared: "app", want: artifact.TypeApp},
		// #TYPE: has no effect on a .def: every one is os regardless.
		{name: "ubuntu24/build-essential", isDef: true, declared: "app", want: artifact.TypeOS},
		{name: "cellranger/9.0.1", declared: "nonsense", want: artifact.TypeApp},
	}
	for _, tt := range tests {
		if got := DeriveType(tt.name, tt.target, tt.isDef, tt.declared); got != tt.want {
			t.Errorf("DeriveType(%q, %q, %v, %q) = %q, want %q",
				tt.name, tt.target, tt.isDef, tt.declared, got, tt.want)
		}
	}
}
