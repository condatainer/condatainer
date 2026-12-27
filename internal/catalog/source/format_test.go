package source

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
)

func laidOut(t *testing.T, kind Kind, in string) (string, []Finding) {
	t.Helper()
	out, found, err := layout(kind, []byte(in))
	if err != nil {
		t.Fatal(err)
	}
	return string(out), found
}

// A recipe's headers go into their groups, a group's keys into their order, and the options of a header into the order of its table.
func TestFormatBuildRecipe(t *testing.T) {
	in := `#!/bin/bash
#ENV: X desc='d' value={prefix}
#TARGET: t/1
#DEP: samtools/1 max=2 min=1
#DESC: A
#NCPU: 2
#TEST: x --version
#PH: v values=2,1 default=1 sort=down arch=amd64
echo "$CNT_BUILD_PREFIX"
`
	want := `#!/bin/bash
#DESC: A
#TARGET: t/1

#PH: v arch=amd64 default=1 sort=down values=2,1

#DEP: samtools/1 min=1 max=2

#ENV: X value={prefix} desc='d'

#NCPU: 2

#TEST: x --version

echo "$CNT_BUILD_PREFIX"
`
	if got, found := laidOut(t, KindBuild, in); got != want || len(found) != 0 {
		t.Errorf("got:\n%s\nfindings %v", got, found)
	}
}

// A helper's #PARAM: and #SLOT: with a description and a list break after the description, and line 2 sits under the name.
//   - #DEP: and #SLOT: stay in the order written, in one group.
//   - #URL_MODE: sits in the group of #DESC:.
func TestFormatHelper(t *testing.T) {
	in := `#!/bin/bash
#BIND: /data
#PARAM: AUTH values=github,microsoft sort=up default=github desc='Provider' export=X
#PARAM: PLAIN default=1
#DEP: r/4 type=app
#SLOT: genome desc='g' choices=a,b env=G
#DEP: py/3 optional=true min=3
#URL_MODE: strip
#DESC: H
echo hi
`
	want := `#!/bin/bash
#DESC: H
#URL_MODE: strip

#DEP: r/4 type=app
#SLOT: genome env=G desc='g' \
#      choices=a,b
#DEP: py/3 min=3 optional=true

#BIND: /data

#PARAM: AUTH  export=X desc='Provider' \
#       default=github sort=up values=github,microsoft
#PARAM: PLAIN default=1

echo hi
`
	if got, found := laidOut(t, KindHelper, in); got != want || len(found) != 0 {
		t.Errorf("got:\n%s\nfindings %v", got, found)
	}
}

// The options of #AUTOUPDATE: take one order in a build recipe and a helper, and start in one column.
func TestFormatAutoupdate(t *testing.T) {
	in := `#!/bin/bash
#AUTOUPDATE: ph.v update_default=true min=1 regex=@version query=a/b source=github
#AUTOUPDATE: ph.long mode=latest max=3 path=a.b filter=x query=u source=json
echo
`
	want := `#!/bin/bash
#AUTOUPDATE: ph.v    source=github query=a/b regex=@version min=1 update_default=true
#AUTOUPDATE: ph.long source=json query=u filter=x path=a.b max=3 mode=latest

echo
`
	for _, kind := range []Kind{KindBuild, KindHelper} {
		if got, found := laidOut(t, kind, in); got != want || len(found) != 0 {
			t.Errorf("%s got:\n%s\nfindings %v", kind, got, found)
		}
	}
}

// Formatting a formatted file changes nothing, and a line the author wrapped by hand is joined and wrapped by the rule.
func TestFormatIsStableAndJoinsHandWraps(t *testing.T) {
	in := "#!/bin/bash\n#PARAM: AUTH values=a,\\\n#   b desc='x' \\\n#   default=a ## note\necho hi\n"
	want := "#!/bin/bash\n#PARAM: AUTH desc='x' \\\n#       default=a values=a,b \\\n#       ## note\n\necho hi\n"
	got, _ := laidOut(t, KindHelper, in)
	if got != want {
		t.Errorf("got:\n%s", got)
	}
	if again, _ := laidOut(t, KindHelper, got); again != got {
		t.Errorf("second pass:\n%s", again)
	}
}

// The options of a run of lines start in one column, and a note follows its line after two blanks. The blanks between options stay.
func TestFormatAlignsARun(t *testing.T) {
	in := "#DEP:  samtools/1   max=2  min=1 ## a\n#DEP: bwa  min=1  ## b\n#DEP: x\n"
	want := "#DEP:  samtools/1 min=1  max=2  ## a\n" +
		"#DEP: bwa" + strings.Repeat(" ", 9) + "min=1  ## b\n" +
		"#DEP: x\n"
	got, _ := laidOut(t, KindBuild, in)
	if got != want {
		t.Errorf("got:\n%s", got)
	}
	if again, _ := laidOut(t, KindBuild, got); again != got {
		t.Errorf("second pass:\n%s", again)
	}
}

// A header that breaks is in its run: its first option lines up with the others, and its second line starts under the name.
func TestFormatAlignsAWrappedHeader(t *testing.T) {
	in := "#!/bin/bash\n#PARAM: MODE desc='m' default=fast\n#PARAM: AUTH values=a,b desc='x'\n#PARAM: LEVEL desc='l'\n"
	want := "#!/bin/bash\n#PARAM: MODE  desc='m' default=fast\n#PARAM: AUTH  desc='x' \\\n#       values=a,b\n#PARAM: LEVEL desc='l'\n"
	if got, _ := laidOut(t, KindHelper, in); got != want {
		t.Errorf("got:\n%s", got)
	}
}

// A note after a list goes on a line of its own, for #PH:, #PARAM: and #SLOT: alike. A note on any other header stays on its line.
func TestFormatPutsANoteAfterAListOnItsOwnLine(t *testing.T) {
	got, _ := laidOut(t, KindBuild, "#PH: v sort=down values=2,1 ## newest first\n#DEP: a min=1 ## kept\n")
	if want := "#PH: v sort=down values=2,1 \\\n#    ## newest first\n\n#DEP: a min=1  ## kept\n"; got != want {
		t.Errorf("got:\n%s", got)
	}
	if again, _ := laidOut(t, KindBuild, got); again != got {
		t.Errorf("second pass:\n%s", again)
	}
	got, _ = laidOut(t, KindHelper, "#PARAM: P default=a values=a,b ## n\n#SLOT: s choices=r/4.4.3,r/4.5.1 ## m\n")
	if want := "#SLOT: s choices=r/4.4.3,r/4.5.1 \\\n#      ## m\n\n#PARAM: P default=a values=a,b \\\n#       ## n\n"; got != want {
		t.Errorf("got:\n%s", got)
	}
}

// A comment above a header moves with it, however many lines it has. A comment set off before the first header stays at the top, and one after the last stays with the code.
func TestFormatCommentsTravelWithTheirHeader(t *testing.T) {
	in := `#!/bin/bash
# Banner for the file.

#NCPU: 2
# why this
# memory
#MEM: 4G
#DESC: A
# last note
echo hi
`
	want := `#!/bin/bash
# Banner for the file.

#DESC: A

#NCPU: 2
# why this
# memory
#MEM: 4G

# last note
echo hi
`
	got, found := laidOut(t, KindBuild, in)
	if got != want || len(found) != 0 {
		t.Errorf("got:\n%s\nfindings %v", got, found)
	}
	if again, _ := laidOut(t, KindBuild, got); again != got {
		t.Errorf("second pass:\n%s", again)
	}
}

// Lines of one key that another key separates are not one run.
func TestFormatAlignsOnlyNeighbours(t *testing.T) {
	in := "#!/bin/bash\n#DEP: samtools/1 min=1\n#SLOT: r env=R\n#DEP: a min=1\n"
	got, _ := laidOut(t, KindHelper, in)
	if want := "#!/bin/bash\n#DEP: samtools/1 min=1\n#SLOT: r env=R\n#DEP: a min=1\n"; got != want {
		t.Errorf("got:\n%s", got)
	}
}

// Each scheduler's directives are a group of their own after the resources, and a header the style does not know comes last.
func TestFormatNativeDirectivesAndUnknown(t *testing.T) {
	in := `#!/bin/bash
#PBS -l walltime=1:00:00
#WHAT: is this
#SBATCH --time=1:00:00
#TIME: 1h
#SBATCH --mem=1G
#DESC: A
#AUTOUPDATE: x
echo "$CNT_BUILD_PREFIX"
`
	want := `#!/bin/bash
#DESC: A

#TIME: 1h

#SBATCH --time=1:00:00
#SBATCH --mem=1G

#PBS -l walltime=1:00:00

#AUTOUPDATE: x

#WHAT: is this

echo "$CNT_BUILD_PREFIX"
`
	if got, found := laidOut(t, KindBuild, in); got != want || len(found) != 0 {
		t.Errorf("got:\n%s\nfindings %v", got, found)
	}
}

// A comment after the last header stays with the code, and the file's line endings stay.
func TestFormatKeepsTailAndLineEndings(t *testing.T) {
	in := "#!/bin/bash\r\n#NCPU: 2\r\n#DESC: A\r\n\r\n# build it\r\necho hi\r\n"
	want := "#!/bin/bash\r\n#DESC: A\r\n\r\n#NCPU: 2\r\n\r\n# build it\r\necho hi\r\n"
	if got, _ := laidOut(t, KindBuild, in); got != want {
		t.Errorf("got %q", got)
	}
}

// A header that cannot be read leaves the file as it is, with a warning that names the file.
func TestFormatLeavesAFileItCannotLayOut(t *testing.T) {
	in := "#!/bin/bash\n#NCPU: 2\n#DESC: A \\\necho hi\n"
	got, found := laidOut(t, KindBuild, in)
	if got != in || len(found) != 1 || found[0].Severity != SeverityWarning || found[0].Message != "the header cannot be read" {
		t.Errorf("got %q, findings %v", got, found)
	}
}

// Format reads the build recipes and helpers, leaves a run script alone, writes only without check, and keeps a file's mode.
func TestFormatFiles(t *testing.T) {
	root := tree(t, map[string]string{
		"recipes/tool/1.0": "#!/bin/bash\n#TARGET: tool/1.0\n#DESC: A tool\nmkdir \"$CNT_BUILD_PREFIX\"\n",
		"helpers/h":        "#!/bin/bash\n#DESC: H\n\necho hi\n",
		"run.sh":           "#!/bin/bash\n#MEM: 1G\n#DESC: x\necho\n",
	})
	if err := os.Chmod(root+"/recipes/tool/1.0", 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := Format([]string{"."}, "", true)
	if err != nil || res.Checked != 2 || len(res.Changed) != 1 || res.Changed[0] != "recipes/tool/1.0" {
		t.Fatalf("check: %+v, err = %v", res, err)
	}
	if data, _ := os.ReadFile(root + "/recipes/tool/1.0"); !strings.HasPrefix(string(data), "#!/bin/bash\n#TARGET") {
		t.Error("check wrote the file")
	}
	if _, err = Format([]string{"run.sh"}, KindRun, false); !errors.Is(err, ErrKind) {
		t.Errorf("a run script: err = %v", err)
	}
	if _, err = Format([]string{"."}, "", false); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(root + "/recipes/tool/1.0")
	if !strings.HasPrefix(string(data), "#!/bin/bash\n#DESC: A tool\n#TARGET: tool/1.0\n\nmkdir") {
		t.Errorf("recipe:\n%s", data)
	}
	if info, _ := os.Stat(root + "/recipes/tool/1.0"); info.Mode().Perm() != 0o755 {
		t.Errorf("mode = %v", info.Mode().Perm())
	}
	if again, _ := Format([]string{"."}, "", true); len(again.Changed) != 0 {
		t.Errorf("second run would change %v", again.Changed)
	}
}

// A formatted helper reads as the same helper.
func TestFormatKeepsWhatAHelperReads(t *testing.T) {
	in := "#!/bin/bash\n#PARAM: AUTH values=github,microsoft default=github desc='Provider' export=X\n#SLOT: g desc='d' choices=r/4.4.3,r/4.5.1 env=G\n"
	got, _ := laidOut(t, KindHelper, in)
	before, err := helperscript.Parse("h", []byte(in))
	if err != nil {
		t.Fatal(err)
	}
	after, err := helperscript.Parse("h", []byte(got))
	if err != nil {
		t.Fatalf("%v\n%s", err, got)
	}
	p, q := before.Params[0], after.Params[0]
	if p.Name != q.Name || p.Default != q.Default || p.Export != q.Export || p.Desc != q.Desc || strings.Join(p.Values, ",") != strings.Join(q.Values, ",") {
		t.Errorf("param %+v became %+v", p, q)
	}
	if a, b := before.Slots[0], after.Slots[0]; a.Name != b.Name || a.Env[0] != b.Env[0] || strings.Join(a.Choices, ",") != strings.Join(b.Choices, ",") {
		t.Errorf("slot %+v became %+v", a, b)
	}
}

// A formatted build recipe reads as the same recipe, but for the lines its headers sit on.
func TestFormatKeepsWhatABuildReads(t *testing.T) {
	in := `#!/bin/bash
#TEST: test -s "$GENOME_FASTA"
#GPU: a100:2
#ENV: GENOME_FASTA desc='Genome of release {{release}}' value={prefix}/genome.fa
#INPUT: genome url=https://example.test/{{release}}.fa.gz arch=noarch
#INPUT: key prompt='Paste the link' arch=noarch
#PH: release default=49 values=47..49 sort=up
# the k-mer sizes
#PH: kmer values=31,21,* \
#   default=31   ## others are taken too
#DEP: salmon/2 max=2.8 min=2.7
#DEP: samtools/1.22
#TIME: 2h
#MEM: 24G
#NCPU: 16
#REDISTRIBUTE: no
#LICENSE: MIT OR Apache-2.0
#URL: https://example.test
#TYPE: data
#TARGET: myproj/index/gencode{{release}}-k{{kmer}}
#DESC: Index, release {{release}}
#MIN_VERSION: 0.0.1
#ENV: INDEX_DIR value={prefix}
echo "$CNT_BUILD_PREFIX"
`
	got, found := laidOut(t, KindBuild, in)
	if got == in || len(found) != 0 {
		t.Fatalf("not laid out, findings %v:\n%s", found, got)
	}
	read := func(text string) *recipe.Recipe {
		rec, _, err := recipe.Check("recipes/index-template", []byte(text))
		if err != nil {
			t.Fatalf("%v\n%s", err, text)
		}
		rec.Text = nil
		res := &rec.Resources
		res.Ncpu.Line, res.Mem.Line, res.Time.Line, res.Gpu.Line = 0, 0, 0, 0
		for i := range rec.Inputs {
			rec.Inputs[i].Line = 0
		}
		for _, axis := range rec.Axes {
			for i := range axis {
				axis[i].Line = 0
			}
		}
		return rec
	}
	if before, after := read(in), read(got); !reflect.DeepEqual(before, after) {
		t.Errorf("recipe %+v\nbecame %+v\n%s", before, after, got)
	}
}
