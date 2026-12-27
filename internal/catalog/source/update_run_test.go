package source

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/catalog/source/autoupdate"
	"github.com/condatainer/condatainer/internal/catalog/source/upstream"
)

// fake answers each query= with its words, and knows which downloads are missing.
type fake struct {
	versions  map[string]string
	withdrawn map[string]bool
	missing   []string // parts of a URL
	asked     []string
}

func (f *fake) Versions(_ context.Context, u autoupdate.Update) (upstream.Versions, error) {
	words, ok := f.versions[u.Query]
	if !ok {
		return upstream.Versions{}, errors.New("the server\nis down")
	}
	return upstream.Versions{Values: strings.Fields(words), Withdrawn: f.withdrawn}, nil
}

func (f *fake) Exists(_ context.Context, url string) (bool, error) {
	f.asked = append(f.asked, url)
	for _, part := range f.missing {
		if strings.Contains(url, part) {
			return true, nil
		}
	}
	return false, nil
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func update(t *testing.T, up Upstream, paths ...string) UpdateResult {
	t.Helper()
	res, err := Update(context.Background(), paths, "", UpdateOptions{}, up)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func messages(found []Finding) string {
	var b strings.Builder
	for _, f := range found {
		fmt.Fprintln(&b, f)
	}
	return b.String()
}

// build is a template with one axis, as an axis line and update lines.
func build(axis string, lines ...string) string {
	out := "#!/bin/bash\n#TARGET: tool/{{v}}\n\n#PH: v " + axis + "\n\n"
	for _, l := range lines {
		out += l + "\n"
	}
	return out + "echo \"$CNT_BUILD_PREFIX\" {{v}}\n"
}

func TestUpdateAList(t *testing.T) {
	const line = "#AUTOUPDATE: ph.v source=npm query=q"
	for name, tc := range map[string]struct {
		axis, gives, want, options string
		lost                       int
		said, refused              string
	}{
		"a range grows":  {axis: "sort=down values=3..1", gives: "1 2 3 4 5", want: "sort=down values=5..1", said: "added 4, 5"},
		"a range splits": {axis: "sort=down values=7..1", gives: "1 2 3 5 6 7", want: "sort=down values=7..5,3..1", lost: 1, said: "removed 4"},
		"up, and open":   {axis: "sort=up values=1.0,1.2,*", gives: "1.0 1.1 1.2", want: "sort=up values=1.0,1.1,1.2,*", said: "added 1.1"},
		"a backport leaves the default": {axis: "default=2.0 sort=down values=2.0,1.0", gives: "1.0 1.1 2.0",
			want: "default=2.0 sort=down values=2.0,1.1,1.0", options: "update_default=true", said: "added 1.1"},
		"the default follows the newest": {axis: "default=1.0 sort=down values=1.0", gives: "1.0 2.0",
			want: "default=2.0 sort=down values=2.0,1.0", options: "update_default=true", said: "default 2.0"},
		"a default is written": {axis: "sort=down values=1.0", gives: "1.0 2.0",
			want: "default=2.0 sort=down values=2.0,1.0", options: "update_default=true", said: "default 2.0"},
		"a removed default moves older": {axis: "default=2.0 sort=down values=3.0,2.0,1.0", gives: "1.0 3.0",
			want: "default=1.0 sort=down values=3.0,1.0", lost: 1, said: "default 1.0"},
		"min cuts, and is not a loss": {axis: "default=1.0 sort=down values=3.0,2.0,1.0", gives: "1.0 2.0 3.0",
			want: "default=2.0 sort=down values=3.0,2.0", options: "min=2.0", said: "removed 1.0"},
		"latest adds and keeps": {axis: "sort=down values=1.0", gives: "2.0", want: "sort=down values=2.0,1.0",
			options: "mode=latest", said: "added 2.0"},
		"a version with a dash is added": {axis: "sort=down values=2024-9", gives: "2024-9 2024-10", want: "sort=down values=2024-10,2024-9", said: "added 2024-10"},
		"keep holds the newest": {axis: "sort=down values=4,3", gives: "1 2 3 4 5 6", want: "sort=down values=6,5,4",
			options: "keep=3", said: "removed 3"},
		"keep cuts a long list": {axis: "sort=up values=1,2,3,*", gives: "1 2 3", want: "sort=up values=2,3,*",
			options: "keep=2", said: "removed 1"},
		"keep fills a short list": {axis: "sort=down values=3", gives: "1 2 3", want: "sort=down values=3,2",
			options: "keep=2", said: "added 2"},
		"keep limits what is new": {axis: "sort=down values=1", gives: "1 2 3 4 5 6 7 8 9 10 11 12", want: "sort=down values=12,11",
			options: "keep=2", said: "added 11, 12"},
		"keep with latest": {axis: "sort=down values=2.0,1.0", gives: "3.0", want: "sort=down values=3.0,2.0",
			options: "mode=latest keep=2", said: "removed 1.0"},
		"keep moves an old default": {axis: "default=1.0 sort=down values=2.0,1.0", gives: "1.0 2.0 3.0",
			want: "default=2.0 sort=down values=3.0,2.0", options: "keep=2", said: "default 2.0"},
		"nothing to do": {axis: "sort=down values=2.0,1.0", gives: "1.0 2.0", want: "sort=down values=2.0,1.0"},
		"what is not a version is not written": {axis: "sort=down values=1.0", gives: "1.0 2;rm 3$(x) 4..5 *",
			want: "sort=down values=1.0"},
		"too many gone":   {axis: "sort=down values=6..1", gives: "1 2", want: "sort=down values=6..1", refused: "4 listed values are gone"},
		"all gone":        {axis: "sort=down values=2,1", gives: "9", want: "sort=down values=2,1", refused: "none of the listed values"},
		"nothing matched": {axis: "sort=down values=1", gives: "", want: "sort=down values=1", refused: "no version that matches"},
		"too many new":    {axis: "sort=down values=1", gives: "1 2 3 4 5 6 7 8 9 10 11 12", want: "sort=down values=1", refused: "11 new values"},
		"a named regex has no limit": {axis: "sort=down values=1", gives: "1 2 3 4 5 6 7 8 9 10 11 12",
			want: "sort=down values=12,11,10,9,8,7,6,5,4,3,2,1", options: "regex=@int", said: "added 2, 3"},
		"another regex has the limit": {axis: "sort=down values=1", gives: "1 2 3 4 5 6 7 8 9 10 11 12",
			want: "sort=down values=1", options: `regex=(\d+)`, refused: "11 new values"},
		"a word":           {axis: "sort=down values=1.0", gives: "1.0 latest", want: "sort=down values=1.0", refused: "no version number"},
		"far above":        {axis: "sort=down values=40", gives: "40 20240101", want: "sort=down values=40", refused: "far above"},
		"the source fails": {axis: "sort=down values=1", gives: "-", want: "sort=down values=1", refused: "the server is down"},
	} {
		l := line
		if tc.options != "" {
			l += " " + tc.options
		}
		dir := tree(t, map[string]string{"recipes/tool-template": build(tc.axis, l)})
		up := &fake{versions: map[string]string{"q": tc.gives}}
		if tc.gives == "-" {
			up.versions = nil
		}
		res := update(t, up, dir)
		want := build(tc.want, l)
		if got := read(t, filepath.Join(dir, "recipes/tool-template")); got != want {
			t.Errorf("%s: got\n%s\nwant\n%s\nfindings:\n%s", name, got, want, messages(res.Findings))
		}
		if res.Lost != tc.lost || (res.Failed == 1) != (tc.refused != "") || (len(res.Changed) == 1) != (want != build(tc.axis, l)) {
			t.Errorf("%s: lost %d, failed %d, changed %v\n%s", name, res.Lost, res.Failed, res.Changed, messages(res.Findings))
		}
		if said := messages(res.Edits); !strings.Contains(said, tc.said) {
			t.Errorf("%s: said %q, want %q", name, said, tc.said)
		}
		if tc.refused != "" && !strings.Contains(messages(res.Findings), "recipes/tool-template:6: error: #AUTOUPDATE: ph.v: ") {
			t.Errorf("%s: %s", name, messages(res.Findings))
		}
		if tc.refused != "" && !strings.Contains(messages(res.Findings), tc.refused) {
			t.Errorf("%s: findings %q, want %q", name, messages(res.Findings), tc.refused)
		}
	}
}

// MaxNew sets the limit, and source=dep has none.
func TestUpdateLimitOfNewValues(t *testing.T) {
	const line = "#AUTOUPDATE: ph.v source=npm query=q"
	files := map[string]string{"recipes/tool-template": build("sort=down values=1", line)}
	var many []string
	for i := 1; i <= 12; i++ {
		many = append(many, fmt.Sprint(i))
		files[fmt.Sprintf("recipes/lib/%d", i)] = "#!/bin/bash\necho \"$CNT_BUILD_PREFIX\"\n"
	}
	files["recipes/want-template"] = "#!/bin/bash\n#TYPE: data\n#TARGET: want/{{v}}\n#PH: v sort=down values=1\n#DEP: lib/{{v}}\n" +
		"#AUTOUPDATE: ph.v source=dep\necho \"$CNT_BUILD_PREFIX\"\n"
	dir := tree(t, files)
	up := &fake{versions: map[string]string{"q": strings.Join(many, " ")}}
	for _, tc := range []struct{ maxNew, failed, changed int }{{5, 1, 1}, {11, 0, 2}} {
		res, err := Update(context.Background(), []string{dir}, "", UpdateOptions{DryRun: true, MaxNew: tc.maxNew}, up)
		if err != nil || res.Failed != tc.failed || len(res.Changed) != tc.changed {
			t.Errorf("MaxNew %d: failed %d, changed %v, err %v\n%s", tc.maxNew, res.Failed, res.Changed, err, messages(res.Findings))
		}
	}
}

// A version whose download is not there does not push an older one out of a keep= list.
func TestUpdateKeepAndAMissingDownload(t *testing.T) {
	text := build("sort=down values=2.0,1.0", "#INPUT: f arch=noarch url=https://example.test/{{v}}.tgz", "#AUTOUPDATE: ph.v source=npm query=q keep=2")
	dir := tree(t, map[string]string{"recipes/tool-template": text})
	res := update(t, &fake{versions: map[string]string{"q": "1.0 2.0 3.0"}, missing: []string{"/3.0"}}, dir)
	if got := read(t, filepath.Join(dir, "recipes/tool-template")); got != text {
		t.Errorf("got\n%s\n%s", got, messages(res.Findings))
	}
}

// A value whose download is not there is held back, and a link with another variable is not asked for.
func TestUpdateChecksDownloads(t *testing.T) {
	text := `#!/bin/bash
#TARGET: tool/{{v}}
#PH: v sort=down values=1.0
#INPUT: f arch=noarch url=https://example.test/{{v}}/tool.tgz
#AUTOUPDATE: ph.v source=npm query=q
# see https://example.test/{{v}}/notes.
curl "https://example.test/{{v}}/${ARCH}" > "$CNT_BUILD_PREFIX"
`
	dir := tree(t, map[string]string{"recipes/tool-template": text})
	up := &fake{versions: map[string]string{"q": "1.0 2.0 3.0"}, missing: []string{"/3.0/"}}
	res := update(t, up, dir)
	if got := read(t, filepath.Join(dir, "recipes/tool-template")); !strings.Contains(got, "values=2.0,1.0\n") {
		t.Errorf("got\n%s", got)
	}
	if found := messages(res.Findings); !strings.Contains(found, "3.0 is not added: https://example.test/3.0/tool.tgz is not there") || res.Failed != 0 {
		t.Errorf("findings:\n%s", found)
	}
	for _, url := range up.asked {
		if strings.Contains(url, "$") || strings.Contains(url, "{{") || strings.HasSuffix(url, ".") {
			t.Errorf("asked for %q", url)
		}
	}
}

func TestUpdateASlotAndAParam(t *testing.T) {
	helper := `#!/bin/bash
#DESC: A helper
#SLOT: r desc='R version' \
#      default=r/4.4.0 sort=down choices=old=r/4.4.0,r/4.3.0,*  ## kept
#PARAM: k desc='K' sort=up values=21,31

#AUTOUPDATE: slot.r source=npm query=r update_default=true
#AUTOUPDATE: param.k source=npm query=k
echo start
`
	dir := tree(t, map[string]string{"helpers/tool": helper})
	res := update(t, &fake{versions: map[string]string{"r": "4.3.0 4.4.0 4.5.0", "k": "21 31 41"}}, dir)
	got := read(t, filepath.Join(dir, "helpers/tool"))
	for _, want := range []string{
		"#      default=r/4.5.0 sort=down choices=r/4.5.0,old=r/4.4.0,r/4.3.0,*  ## kept\n",
		"#PARAM: k desc='K' sort=up values=21,31,41\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in\n%s\n%s", want, got, messages(res.Findings))
		}
	}
}

func TestUpdateADependency(t *testing.T) {
	const text = `#!/bin/bash
#DEP: samtools/1 min=1.10
#DEP: r-data.table/1.14

#AUTOUPDATE: dep.samtools.max source=npm query=s
#AUTOUPDATE: dep.r-data.table.version source=npm query=r
echo "$CNT_BUILD_PREFIX"
`
	dir := tree(t, map[string]string{"recipes/grch38/x/y": text})
	path := filepath.Join(dir, "recipes/grch38/x/y")
	up := &fake{versions: map[string]string{"s": "1.20 1.22 2.0 1.30", "r": "1.15 1.16"}, withdrawn: map[string]bool{"1.30": true}}
	res := update(t, up, dir)
	got := read(t, path)
	for _, want := range []string{"#DEP: samtools/1 min=1.10 max=1.22\n", "#DEP: r-data.table/1.16\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in\n%s\n%s", want, got, messages(res.Findings))
		}
	}
	up.versions = map[string]string{"s": "1.21", "r": "1.16"}
	res = update(t, up, dir)
	if read(t, path) != got || res.Failed != 1 || !strings.Contains(messages(res.Findings), "older than 1.22") {
		t.Errorf("an older version: %s", messages(res.Findings))
	}
}

const gtf = `#!/bin/bash
#TARGET: grcm39/gtf/gencode/M{{g}}
#PH: g sort=down values=37..35
#AUTOUPDATE: ph.g source=npm query=g
echo "$CNT_BUILD_PREFIX" {{g}}
`

const star = `#!/bin/bash
#TARGET: grcm39/star/gencodeM{{g}}
#PH: g sort=down values=35,34
#DEP: grcm39/gtf/gencode/M{{g}}
#AUTOUPDATE: ph.g source=dep
echo "$CNT_BUILD_PREFIX" {{g}}
`

// source=dep follows what the source's recipes offer: after their own update in the same run, and from disk when only one file is named.
func TestUpdateFromTheSourcesRecipes(t *testing.T) {
	files := map[string]string{"recipes/grcm39/a-star-template": star, "recipes/grcm39/gtf-template": gtf}
	up := &fake{versions: map[string]string{"g": "35 36 37 38"}}

	dir := tree(t, files)
	res := update(t, up, dir)
	if got := read(t, filepath.Join(dir, "recipes/grcm39/a-star-template")); !strings.Contains(got, "values=38,37,36,35\n") {
		t.Errorf("the whole source:\n%s\n%s", got, messages(res.Findings))
	}

	dir = tree(t, files)
	res = update(t, up, filepath.Join(dir, "recipes/grcm39/a-star-template"))
	got := read(t, filepath.Join(dir, "recipes/grcm39/a-star-template"))
	if !strings.Contains(got, "values=37,36,35\n") || res.Lost != 1 || read(t, filepath.Join(dir, "recipes/grcm39/gtf-template")) != gtf {
		t.Errorf("one file: lost %d\n%s\n%s", res.Lost, got, messages(res.Findings))
	}

	// With no recipes/ in the path, the others are not known and nothing changes.
	dir = tree(t, files)
	t.Chdir(filepath.Join(dir, "recipes", "grcm39"))
	res, err := Update(context.Background(), []string{"a-star-template"}, KindBuild, UpdateOptions{}, up)
	if err != nil || res.Failed != 1 || len(res.Changed) != 0 || !strings.Contains(messages(res.Findings), "needs the source's recipes/") {
		t.Errorf("err %v, changed %v\n%s", err, res.Changed, messages(res.Findings))
	}

	// A line that its #DEP: lines cannot answer says why, and changes nothing.
	for want, lines := range map[string]string{
		"no recipe of the source provides #DEP: grcm39/gtf-gencode/M{{v}}": "#DEP: grcm39/gtf-gencode/M{{v}}",
		"none of the listed values":                                        "#DEP: grcm39/gtf/{{v}}",
		"no version is provided for every #DEP: that uses {{v}}":           "#DEP: grcm39/gtf/M{{v}}\n#DEP: other/{{v}}",
	} {
		dir = tree(t, map[string]string{
			"recipes/grcm39/gtf-template": "#!/bin/bash\n#TYPE: data\n#TARGET: grcm39/gtf/M{{r}}\n#PH: r sort=down values=39,38\necho \"$CNT_BUILD_PREFIX\" {{r}}\n",
			"recipes/other/1":             "#!/bin/bash\necho \"$CNT_BUILD_PREFIX\"\n",
			"recipes/want-template": "#!/bin/bash\n#TYPE: data\n#TARGET: want/{{v}}\n#PH: v sort=down values=38\n" + lines +
				"\n#AUTOUPDATE: ph.v source=dep\necho \"$CNT_BUILD_PREFIX\"\n",
		})
		res = update(t, up, filepath.Join(dir, "recipes/want-template"))
		if res.Failed != 1 || len(res.Changed) != 0 || !strings.Contains(messages(res.Findings), want) {
			t.Errorf("%s: failed %d, changed %v\n%s", lines, res.Failed, res.Changed, messages(res.Findings))
		}
	}

	// A recipe that cannot be read leaves what is offered unknown.
	files["recipes/broken"] = "#!/bin/bash\n#NOPE: x\n"
	dir = tree(t, files)
	res = update(t, up, filepath.Join(dir, "recipes/grcm39/a-star-template"))
	if res.Failed != 1 || len(res.Changed) != 0 || !strings.Contains(messages(res.Findings), "cannot be read") {
		t.Errorf("a broken provider: %s", messages(res.Findings))
	}
}

// source=dep fills a slot with what the source's recipes build under the name in its choices.
func TestUpdateASlotFromTheSourcesRecipes(t *testing.T) {
	const helper = `#!/bin/bash
#DESC: A helper
#SLOT: tool desc='Version' default=tool/1.5 sort=down choices=tool/1.5,tool/1.0
#AUTOUPDATE: slot.tool source=dep min=1.0
echo start
`
	files := map[string]string{
		"recipes/tool-template": "#!/bin/bash\n#TARGET: tool/{{v}}\n#PH: v sort=down values=3.0,2.0,1.0\n" +
			"#AUTOUPDATE: ph.v source=npm query=t\necho \"$CNT_BUILD_PREFIX\" {{v}}\n",
		"recipes/tool/0.5": "#!/bin/bash\necho \"$CNT_BUILD_PREFIX\"\n",
		"helpers/svc":      helper,
	}
	up := &fake{versions: map[string]string{"t": "1.0 2.0 3.0 4.0"}}
	const onDisk = "default=tool/1.0 sort=down choices=tool/3.0,tool/2.0,tool/1.0\n"
	for name, tc := range map[string]struct{ path, want string }{
		// The recipe's own line adds 4.0 first, and min= keeps 0.5 out.
		"the whole source": {"", "default=tool/1.0 sort=down choices=tool/4.0,tool/3.0,tool/2.0,tool/1.0\n"},
		"the helper alone": {"helpers/svc", onDisk},
		"the helpers":      {"helpers", onDisk},
	} {
		dir := tree(t, files)
		res := update(t, up, filepath.Join(dir, tc.path))
		if got := read(t, filepath.Join(dir, "helpers/svc")); !strings.Contains(got, tc.want) || res.Lost != 1 || res.Failed != 0 {
			t.Errorf("%s: lost %d, failed %d\n%s\n%s", name, res.Lost, res.Failed, got, messages(res.Findings))
		}
	}

	failed := func(files map[string]string, kind Kind, path, want string) {
		t.Helper()
		dir := tree(t, files)
		t.Chdir(filepath.Join(dir, "helpers"))
		res, err := Update(context.Background(), []string{path}, kind, UpdateOptions{}, up)
		if err != nil || res.Failed != 1 || len(res.Changed) != 0 || !strings.Contains(messages(res.Findings), want) {
			t.Errorf("%s: failed %d, changed %v, err %v\n%s", want, res.Failed, res.Changed, err, messages(res.Findings))
		}
	}
	// With no recipes/ or helpers/ in the path, the source is not known.
	failed(map[string]string{"recipes/tool/1.0": files["recipes/tool/0.5"], "helpers/svc": helper}, KindHelper, "svc", "needs the source's recipes/")
	failed(map[string]string{"helpers/svc": helper}, "", "../helpers/svc", "needs the source's recipes/")
	failed(map[string]string{"recipes/other/1.0": files["recipes/tool/0.5"], "helpers/svc": helper}, "", "../helpers/svc", "no recipe of the source builds tool")
}

// A dry run says the same and writes nothing, a rewrite that lint refuses is not made, and a bad line does not stop the others.
func TestUpdateDryRunAndRefusals(t *testing.T) {
	text := build("sort=down values=1.0", "#AUTOUPDATE: ph.v source=npm query=q", "#AUTOUPDATE: ph.nope source=npm query=q")
	dir := tree(t, map[string]string{"recipes/tool-template": text})
	up := &fake{versions: map[string]string{"q": "1.0 2.0"}}
	res, err := Update(context.Background(), []string{dir}, "", UpdateOptions{DryRun: true}, up)
	if err != nil || len(res.Changed) != 1 || len(res.Edits) != 1 || res.Lines != 2 || res.Failed != 1 ||
		read(t, filepath.Join(dir, "recipes/tool-template")) != text {
		t.Errorf("err %v, res %+v", err, res)
	}

	long := strings.Repeat("9", 120)
	dir = tree(t, map[string]string{"recipes/tool-template": text})
	res = update(t, &fake{versions: map[string]string{"q": "1.0 1." + long}}, dir)
	if len(res.Changed) != 0 || !strings.Contains(messages(res.Findings), "not written, since the result has an error") {
		t.Errorf("a name too long for a tag:\n%s", messages(res.Findings))
	}

	done, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Update(done, []string{dir}, "", UpdateOptions{}, up); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}

// A slot with a line per distro is filled line by line from that distro's recipes, and a line that cannot be filled does not stop the others.
func TestUpdateASlotWithALinePerDistro(t *testing.T) {
	const recipe = "#!/bin/bash\necho \"$CNT_BUILD_PREFIX\"\n"
	const helper = `#!/bin/bash
#SLOT: r distro=ubuntu22 default=r/4.4.3 sort=down choices=r/4.4.3
#SLOT: r distro=ubuntu24 default=r/4.5.3 sort=down choices=r/4.5.3,r/4.4.3
#SLOT: r distro=ubuntu26 default=r/4.6.1 sort=down choices=r/4.6.1
#AUTOUPDATE: slot.r source=dep update_default=true
echo start
`
	dir := tree(t, map[string]string{
		"recipes/ubuntu22/r/4.4.3": recipe,
		"recipes/ubuntu22/r/4.5.3": recipe,
		"recipes/ubuntu24/r/4.5.3": recipe,
		"recipes/ubuntu24/r/4.6.1": recipe,
		"recipes/r/9.9":            recipe, // an app of the same name answers no line
		"helpers/svc":              helper,
	})
	res := update(t, &fake{}, dir)

	got := read(t, filepath.Join(dir, "helpers/svc"))
	for _, want := range []string{
		"#SLOT: r distro=ubuntu22 default=r/4.5.3 sort=down choices=r/4.5.3,r/4.4.3\n",
		"#SLOT: r distro=ubuntu24 default=r/4.6.1 sort=down choices=r/4.6.1,r/4.5.3\n",
		"#SLOT: r distro=ubuntu26 default=r/4.6.1 sort=down choices=r/4.6.1\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	// 4.4.3 has no ubuntu24 recipe, so only that line loses it.
	if res.Failed != 1 || res.Partial != 1 || res.Lost != 1 || !strings.Contains(messages(res.Findings), "distro=ubuntu26: no recipe of the source builds ubuntu26/r") {
		t.Errorf("failed %d, lost %d\n%s", res.Failed, res.Lost, messages(res.Findings))
	}

	broken := tree(t, map[string]string{"recipes/ubuntu22/r/4.4.3": "#!/bin/bash\n#TYPE: os\n", "helpers/svc": helper})
	res = update(t, &fake{}, filepath.Join(broken, "helpers/svc"))
	if got := messages(res.Findings); res.Failed != 1 || res.Partial != 0 || !strings.Contains(got, "cannot be read") || strings.Contains(got, "distro=") {
		t.Errorf("an unreadable recipe: failed %d\n%s", res.Failed, got)
	}
}

// editing changes a file while the run asks for versions, as an author with an open editor does.
type editing struct {
	fake
	path, text string
}

func (e *editing) Versions(ctx context.Context, u autoupdate.Update) (upstream.Versions, error) {
	if err := os.WriteFile(e.path, []byte(e.text), 0o644); err != nil {
		return upstream.Versions{}, err
	}
	return e.fake.Versions(ctx, u)
}

func TestUpdateKeepsAnEditMadeDuringTheRun(t *testing.T) {
	text := build("values=1.0 sort=down", "#AUTOUPDATE: ph.v source=github query=o/r regex=@semver")
	root := tree(t, map[string]string{"recipes/a-template": text, "recipes/b-template": strings.ReplaceAll(text, "tool/", "other/")})
	a, b := filepath.Join(root, "recipes/a-template"), filepath.Join(root, "recipes/b-template")
	edited := text + "# my line\n"
	res := update(t, &editing{fake{versions: map[string]string{"o/r": "1.0 1.1"}}, a, edited}, root)
	if got := read(t, a); got != edited {
		t.Errorf("the edit was lost:\n%s", got)
	}
	if !strings.Contains(read(t, b), "1.1") || len(res.Changed) != 1 || len(res.Edits) != 1 {
		t.Errorf("changed %v, edits %v; want only b", res.Changed, res.Edits)
	}
	if res.Failed != 1 || !strings.Contains(messages(res.Findings), "not written: the file was changed") {
		t.Errorf("failed %d: %s", res.Failed, messages(res.Findings))
	}
}

func TestRewriteFollowsALinkAndKeepsTheMode(t *testing.T) {
	dir := t.TempDir()
	file, link := filepath.Join(dir, "file"), filepath.Join(dir, "link")
	if err := os.WriteFile(file, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("file", link); err != nil {
		t.Fatal(err)
	}
	if err := rewrite(link, []byte("old"), []byte("new")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 || read(t, file) != "new" {
		t.Errorf("link is %v, %v, and the file holds %q", info.Mode(), err, read(t, file))
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm()&0o700 != 0o700 {
		t.Errorf("mode = %v, %v", info.Mode(), err)
	}
}
