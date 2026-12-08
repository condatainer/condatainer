package source

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/catalog"
)

const indexTemplate = `#!/bin/bash
#MIN_VERSION: 0.0.1
#DESC: STAR <b>
#URL: https://example.test/star
#TYPE: data
#TARGET: star/{{v}}-k{{k}}
#PH: v values=2.7.11b,2.7.9a sort=down default=2.7.9a
#PH: k arch=amd64 values=31
#DEP: samtools/1.22
#INPUT: bin arch=amd64 url=https://example.test/a
#ENV: STAR_HOME value={prefix}
echo "$CNT_BUILD_PREFIX"
`

func indexTree(t *testing.T) string {
	return tree(t, map[string]string{
		"recipes/tool/1.0":      goodRecipe,
		"recipes/star-template": indexTemplate,
		"recipes/base/1.0.def":  "#DESC: A base image\nBootstrap: docker\nFrom: ubuntu:24.04\n",
		"helpers/jupyter":       goodHelper,
		"helpers/nodesc":        "#!/bin/bash\n#MIN_VERSION: 0.0.1\necho hi\n",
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

// A clean source gets both indexes, each as .gz and as plain text that holds the same document, as testdata/index/ has them.
func TestIndexWritesBothIndexes(t *testing.T) {
	expected, err := filepath.Abs("testdata/index")
	if err != nil {
		t.Fatal(err)
	}
	root := indexTree(t)
	res, out, err := Index(".")
	if err != nil || res.Errors() != 0 {
		t.Fatalf("err = %v, findings = %v", err, lines(res))
	}
	if out.Recipes != 3 || out.Helpers != 2 || len(out.Changed) != 4 {
		t.Errorf("indexed = %+v", out)
	}
	for _, name := range []string{"recipes.json", "helpers.json"} {
		got, err := os.ReadFile(filepath.Join(root, "index", name))
		if err != nil {
			t.Fatal(err)
		}
		want, err := os.ReadFile(filepath.Join(expected, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s:\n%s\nwant:\n%s", name, got, want)
		}
		if !bytes.Equal(got, readGz(t, filepath.Join(root, "index", name+".gz"))) {
			t.Errorf("%s: the .gz holds another document", name)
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
	if entries["tool/1.0"].Path != "recipes/tool/1.0" || entries["star-template"].TargetTemp != "star/{{v}}-k{{k}}" {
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
