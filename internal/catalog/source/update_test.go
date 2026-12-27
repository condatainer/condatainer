package source

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/module"
)

const updatedRecipe = `#!/bin/bash
#TARGET: grch38/star/{{star}}/gencode{{gencode}}-{{loose}}{{split}}

#PH: star sort=down values=2.7.11b,2.7.10a
#PH: gencode sort=down values=50..22
#PH: loose values=1,2
#PH: split arch=amd64 sort=down values=1
#PH: split arch=arm64 sort=down values=1

#DEP: star/{{star}}
#DEP: grch38/gtf/gencode/M{{gencode}}
#DEP: samtools/1 min=1.10
#DEP: r-data.table/1.0
LINES
echo "$CNT_BUILD_PREFIX"
`

const updatedHelper = `#!/bin/bash
#DESC: A helper
#SLOT: igv sort=down choices=igv/2.19.9,igv/2.19.8
#SLOT: mixed sort=down choices=r/4.5.1,python/3.12
#SLOT: open
#SLOT: per distro=ubuntu22 sort=down choices=r/4.4.3
#SLOT: per distro=ubuntu24 sort=down choices=r/4.6.1
#SLOT: half distro=ubuntu22 sort=down choices=r/4.4.3
#SLOT: half distro=ubuntu24 choices=r/4.6.1
#PARAM: mode desc='Mode' sort=up values=a,b
#PARAM: free desc='Free text'
#DEP: openjdk/17
LINES
echo start
`

// updateFindings checks the given #AUTOUPDATE: lines in a file of kind, and returns what is found.
func updateFindings(t *testing.T, kind Kind, lines ...string) []Finding {
	t.Helper()
	dir := t.TempDir()
	name, text := "recipes/grch38/star-template", updatedRecipe
	if kind == KindHelper {
		name, text = "helpers/tool", updatedHelper
	}
	path := filepath.Join(dir, name)
	var block strings.Builder
	for _, l := range lines {
		fmt.Fprintf(&block, "#AUTOUPDATE: %s\n", l)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(text, "LINES\n", block.String(), 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := CheckUpdates([]string{dir}, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Checked != 1 || res.Lines != len(lines) {
		t.Fatalf("checked %d file(s) and %d line(s), want 1 and %d: %v", res.Checked, res.Lines, len(lines), res.Findings)
	}
	return res.Findings
}

func TestCheckUpdatesAcceptsEachTargetAndSource(t *testing.T) {
	recipeLines := []string{
		`ph.star source=conda query=bioconda::star min=2.7.0b`,
		`ph.gencode source=dep`,
		`dep.samtools.max source=github query=samtools/samtools regex=@version`,
		`dep.samtools.version source=git query=https://github.com/samtools/samtools regex=^(\d+\.\d+)$`,
		`dep.r-data.table.version source=pypi query=data.table regex=@version`,
	}
	helperLines := []string{
		`slot.igv source=listing query=https://example.test/ regex=igv-(\d+\.\d+) update_default=true mode=latest`,
		`param.mode source=json query=https://example.test/v.json path=versions[].id`,
		`dep.openjdk.version source=docker query=eclipse-temurin filter=17,21 regex=@int`,
	}
	for kind, lines := range map[Kind][]string{KindBuild: recipeLines, KindHelper: helperLines} {
		if found := updateFindings(t, kind, lines...); len(found) != 0 {
			t.Errorf("%s: %v", kind, found)
		}
	}
	for _, line := range []string{
		`ph.star source=npm query=@scope/name regex=@semver-pre`,
		`ph.star source=xml query=http://example.test/m.xml path=versioning/versions/version`,
		`ph.star source=docker query=ghcr.io/owner/image regex=@semver`,
		`ph.star source=docker query=docker.io/library/ubuntu filter=22 regex=@version`,
	} {
		if found := updateFindings(t, KindBuild, line); len(found) != 0 {
			t.Errorf("%s: %v", line, found)
		}
	}
	for _, line := range []string{`slot.igv source=dep`, `slot.per source=dep`} {
		if found := updateFindings(t, KindHelper, line); len(found) != 0 {
			t.Errorf("%s: a slot from the recipes: %v", line, found)
		}
	}
}

func TestCheckUpdatesRefuses(t *testing.T) {
	const conda = " source=conda query=bioconda::star"
	for _, tc := range []struct {
		kind       Kind
		line, want string
	}{
		{KindBuild, "star" + conda, `"star" is not ph.<name>`},
		{KindBuild, "body.star" + conda, `is not ph.<name>`},
		{KindBuild, "dep.samtools" + conda, "does not end in .version or .max"},
		{KindBuild, "ph.nope" + conda, "there is no #PH: nope"},
		{KindBuild, "ph.loose" + conda, "needs sort="},
		{KindBuild, "ph.split" + conda, "is on 2 lines"},
		{KindBuild, "slot.igv" + conda, "there is no helper #SLOT: igv"},
		{KindBuild, "dep.bcftools.max" + conda, "no #DEP: names bcftools"},
		{KindBuild, "dep.star.version" + conda, "is filled from #PH:"},
		{KindBuild, "dep.samtools.max update_default=true" + conda, "update_default= is for a list"},
		{KindBuild, "dep.samtools.max mode=latest" + conda, "mode= is for a list"},
		{KindBuild, "ph.star mode=newest" + conda, "mode=newest is not latest"},
		{KindBuild, "dep.samtools.max keep=3" + conda, "keep= is for a list"},
		{KindBuild, "ph.star keep=0" + conda, "is not a whole number of 1 or more"},
		{KindBuild, "ph.star query=x", "source= is required"},
		{KindBuild, "ph.star source=cmd query=x", "source=cmd is not a source"},
		{KindBuild, "ph.star source=conda", "needs query="},
		{KindBuild, "ph.star source=conda query=star", "is not channel::name"},
		{KindBuild, "ph.star source=github query=star regex=@version", "is not owner/repo"},
		{KindBuild, "ph.star source=pypi query=a/b", "is not a project name"},
		{KindBuild, "ph.star source=listing query=https://example.test/", "needs regex="},
		{KindBuild, "ph.star source=listing query=ftp://example.test/ regex=(1)", "is not a URL"},
		{KindBuild, "ph.star source=git query=ext::sh regex=@version", "is not a URL"},
		{KindBuild, "ph.star source=json query=https://example.test/", "needs path="},
		{KindBuild, "ph.star path=a" + conda, "takes no path="},
		{KindBuild, "ph.star filter=a" + conda, "takes no filter="},
		{KindBuild, "ph.star source=docker query=ghcr.io/o/i filter=a regex=@int", "filter= is for Docker Hub"},
		{KindBuild, "ph.star regex=@newest" + conda, "is not @int"},
		{KindBuild, "ph.star regex=((" + conda, "does not compile"},
		{KindBuild, `ph.star regex=\d+` + conda, "not anchored"},
		{KindBuild, "ph.gencode source=dep query=grch38/gtf/gencode", "takes no query="},
		{KindBuild, "ph.gencode source=dep regex=@int", "takes no regex="},
		{KindBuild, "ph.loose source=dep", "needs a #DEP: that holds {{loose}}"},
		{KindBuild, "dep.samtools.max source=dep", "so the target is ph.<name> or slot.<name>"},
		{KindBuild, "ph.star frequency=daily" + conda, "frequency"},
		{KindHelper, "slot.nope" + conda, "there is no helper #SLOT: nope"},
		{KindHelper, "slot.open" + conda, "has no choices="},
		{KindHelper, "slot.mixed" + conda, "names two modules, r and python"},
		{KindHelper, "slot.per" + conda, "has a line per distro, so only source=dep fills it"},
		{KindHelper, "slot.half source=dep", "needs sort="},
		{KindHelper, "param.free" + conda, "has no values="},
		{KindHelper, "ph.igv" + conda, "there is no #PH: igv"},
		{KindHelper, "param.mode source=dep", "so the target is ph.<name> or slot.<name>"},
	} {
		found := updateFindings(t, tc.kind, tc.line)
		if !hasFinding(found, SeverityError, tc.want) {
			t.Errorf("%s: want an error with %q, got %v", tc.line, tc.want, found)
		}
	}
}

func hasFinding(found []Finding, severity Severity, text string) bool {
	for _, f := range found {
		if f.Severity == severity && strings.Contains(f.Message, text) {
			return true
		}
	}
	return false
}

func TestCheckUpdatesWarns(t *testing.T) {
	for line, want := range map[string]string{
		"ph.star source=github query=a/b":                       "has no regex=",
		`ph.star source=conda query=bioconda::star regex=(\d+)`: "anchor regex=",
	} {
		found := updateFindings(t, KindBuild, line)
		if len(found) != 1 || !hasFinding(found, SeverityWarning, want) {
			t.Errorf("%s: want the one warning %q, got %v", line, want, found)
		}
	}
}

// A target has one line, and a finding names the line it is on.
func TestCheckUpdatesRefusesASecondOwner(t *testing.T) {
	line := "ph.star source=conda query=bioconda::star"
	found := updateFindings(t, KindBuild, line, line)
	if len(found) != 1 || found[0].Line != 15 || !strings.Contains(found[0].Message, "the target of line 14 too") {
		t.Errorf("found = %v", found)
	}
}

// A recipe that takes versions from itself, or from a name with a placeholder, is refused.
func TestCheckProviders(t *testing.T) {
	for dep, want := range map[string]string{
		"tool/{{v}}":        "is this recipe",
		"x/{{v}}/y":         "is not in the last part",
		"x/{{other}}/{{v}}": "has a placeholder before its last part",
		"x/{{v}}-{{other}}": "has two placeholders in its last part",
	} {
		parsed, err := module.ParseDep(dep)
		if err != nil {
			t.Fatal(err)
		}
		doc := declared{module: "tool/{{v}}", deps: []module.Dep{parsed}}
		if err := checkProviders("v", doc); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", dep, err, want)
		}
	}
}

// A file with no update line is not read, one that its reader refuses reports that, and a line below the header block is warned about.
func TestCheckUpdatesFiles(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"recipes/a/1": "#!/bin/bash\n#NOPE: x\necho\n",
		"recipes/b/1": "#!/bin/bash\n#NOPE: x\n#AUTOUPDATE: ph.v source=dep\necho\n",
		"recipes/c/1": "#!/bin/bash\necho\n#AUTOUPDATE: ph.v source=dep\n",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res, err := CheckUpdates([]string{dir}, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Checked != 3 || res.Lines != 1 || len(res.Findings) != 2 || res.Errors() != 1 {
		t.Errorf("res = %+v", res)
	}
	if _, err := CheckUpdates([]string{dir}, KindRun); !errors.Is(err, ErrKind) {
		t.Errorf("--kind run: err = %v", err)
	}
}
