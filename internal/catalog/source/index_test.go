package source

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/catalog"
)

const indexTemplate = `#!/bin/bash
#DESC: STAR <b>
#TYPE: data
#TARGET: star/{{v}}
#PH: v values=2.7.11b,2.7.9a sort=down default=2.7.9a
#DEP: samtools/1.22
#INPUT: bin arch=amd64 url=https://example.test/a
#ENV: STAR_HOME value={prefix}
echo "$CNT_BUILD_PREFIX"
`

func indexTree(t *testing.T) string {
	return tree(t, map[string]string{
		"recipes/tool/1.0":      goodRecipe,
		"recipes/star-template": indexTemplate,
		"helpers/jupyter":       goodHelper,
		"helpers/nodesc":        "#!/bin/bash\necho hi\n",
	})
}

func readGz(t *testing.T, path string) []byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A clean source gets both indexes, each as .gz and as plain text that holds the same document, with the entries the client reads.
func TestIndexWritesBothIndexes(t *testing.T) {
	root := indexTree(t)
	res, out, err := Index(".")
	if err != nil || res.Errors() != 0 {
		t.Fatalf("err = %v, findings = %v", err, lines(res))
	}
	if out.Recipes != 2 || out.Helpers != 2 || len(out.Changed) != 4 {
		t.Errorf("indexed = %+v", out)
	}
	for _, name := range []string{"recipes", "helpers"} {
		plain, err := os.ReadFile(root + "/index/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(plain, readGz(t, root+"/index/"+name+".json.gz")) {
			t.Errorf("%s: the .gz holds another document", name)
		}
	}
	recipes, _ := os.ReadFile(root + "/index/recipes.json")
	for _, want := range []string{
		`"schema_version": 1,`,
		`"star-template": {`,
		`"description": "STAR <b>"`,
		`"target_template": "star/{{v}}"`,
		`"deps": ["samtools/1.22"]`,
		`"arch": ["amd64"]`,
		`"env": ["STAR_HOME"]`,
		`"v": [{"default": "2.7.9a", "values": ["2.7.11b", "2.7.9a"]}]`,
	} {
		if !strings.Contains(string(recipes), want) {
			t.Errorf("recipes.json lacks %s:\n%s", want, recipes)
		}
	}
	if strings.Contains(string(recipes), "is_template") {
		t.Error("is_template is written; it is derived on read")
	}

	helpers, _ := os.ReadFile(root + "/index/helpers.json")
	sum := sha256.Sum256([]byte(goodHelper))
	for _, want := range []string{
		`"description": "A helper"`,
		`"path": "helpers/jupyter"`,
		`"sha256": "` + hex.EncodeToString(sum[:]) + `"`,
	} {
		if !strings.Contains(string(helpers), want) {
			t.Errorf("helpers.json lacks %s:\n%s", want, helpers)
		}
	}
}

// The index reads back through the catalog's own decoder, which is the reader of a client.
func TestIndexReadsBack(t *testing.T) {
	root := indexTree(t)
	if _, _, err := Index("."); err != nil {
		t.Fatal(err)
	}
	var entries map[string]struct {
		Path       string `json:"path"`
		TargetTemp string `json:"target_template"`
	}
	if err := catalog.DecodeIndex(readGz(t, root+"/index/recipes.json.gz"), "recipes", &entries); err != nil {
		t.Fatal(err)
	}
	if entries["tool/1.0"].Path != "recipes/tool/1.0" || entries["star-template"].TargetTemp != "star/{{v}}" {
		t.Errorf("entries = %+v", entries)
	}
}

// A second run writes nothing, and a change to one recipe rewrites the recipes index only.
func TestIndexLeavesACurrentIndexAlone(t *testing.T) {
	root := indexTree(t)
	if _, _, err := Index("."); err != nil {
		t.Fatal(err)
	}
	_, out, err := Index(".")
	if err != nil || len(out.Changed) != 0 {
		t.Errorf("second run changed %v, err = %v", out.Changed, err)
	}
	if err := os.WriteFile(root+"/recipes/tool/1.0", []byte(strings.Replace(goodRecipe, "A tool", "Another", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	_, out, err = Index(".")
	if err != nil || len(out.Changed) != 2 || !strings.HasPrefix(out.Changed[0], "index/recipes.json") {
		t.Errorf("changed %v, err = %v", out.Changed, err)
	}
}

// A source with a problem gets its findings and no index.
func TestIndexRefusesAProblem(t *testing.T) {
	root := tree(t, map[string]string{"recipes/tool/1.0": "#!/bin/bash\n#NOPE: x\n"})
	res, out, err := Index(".")
	if err != nil || res.Errors() == 0 || len(out.Changed) != 0 {
		t.Errorf("err = %v, findings = %v, changed = %v", err, lines(res), out.Changed)
	}
	if _, err := os.Stat(root + "/index"); err == nil {
		t.Error("index/ was created")
	}
}

// A folder that is not a source root is refused.
func TestIndexNeedsASourceRoot(t *testing.T) {
	tree(t, map[string]string{"notes/a": "x"})
	if _, _, err := Index("."); err == nil || !strings.Contains(err.Error(), "not a source") {
		t.Errorf("err = %v", err)
	}
}

// An entry carries the minimum its file writes, and none when it writes none.
func TestIndexCopiesAFilesMinimum(t *testing.T) {
	root := tree(t, map[string]string{
		"recipes/tool/1.0": "#!/bin/bash\n#MIN_VERSION: 0.0.2\necho \"$CNT_BUILD_PREFIX\"\n",
		"recipes/tool/0.9": "#!/bin/bash\necho \"$CNT_BUILD_PREFIX\"\n",
		"helpers/new":      "#!/bin/bash\n#MIN_VERSION: 0.0.1\necho\n",
		"helpers/old":      "#!/bin/bash\necho\n",
	})
	if res, _, err := Index("."); err != nil || res.Errors() != 0 {
		t.Fatalf("err = %v, findings = %v", err, lines(res))
	}
	text, err := os.ReadFile(root + "/index/helpers.json")
	if err != nil || strings.Count(string(text), `"min_version"`) != 1 || !strings.Contains(string(text), `"min_version": "0.0.1"`) {
		t.Errorf("helpers.json = %s, %v", text, err)
	}
	text, err = os.ReadFile(root + "/index/recipes.json")
	if err != nil || strings.Count(string(text), `"min_version"`) != 1 || !strings.Contains(string(text), `"min_version": "0.0.2"`) {
		t.Errorf("recipes.json = %s, %v", text, err)
	}
}
