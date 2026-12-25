package cmd

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/catalog/source"
	"github.com/condatainer/condatainer/internal/catalog/source/autoupdate"
	"github.com/condatainer/condatainer/internal/notation"

	"github.com/spf13/cobra"
)

// Every header and option has a description, with its single quotes in pairs.
func TestEveryHeaderIsDescribed(t *testing.T) {
	check := func(name, doc string) {
		if doc == "" {
			t.Errorf("%s has no doc: tag", name)
		}
		if strings.Count(doc, "'")%2 != 0 {
			t.Errorf("%s: a single quote marks text a file writes, so they come in pairs: %q", name, doc)
		}
	}
	for _, kind := range headerKinds() {
		for _, h := range kind.headers() {
			check(kind.title+" "+h.Key, h.Doc)
			for _, o := range h.Options {
				check(kind.title+" "+h.Key+" "+o.Name+"=", o.Doc)
			}
		}
	}
}

// lintExample runs the checks of `source lint` on text as a file of kind named name.
func lintExample(t *testing.T, kind headerKind, name string, text []byte) {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, text, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := source.Lint([]string{path}, source.Kind(kind.kind), source.LevelDeprecated)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range res.Findings {
		t.Errorf("%s: %s", kind.title, f)
	}
}

// Every complete example passes `source lint` for its kind, and every one in a folder is on the page.
func TestCompleteExamplesPassLint(t *testing.T) {
	for _, kind := range headerKinds() {
		var listed []string
		for _, e := range kind.complete {
			listed = append(listed, e.file)
			text, err := fs.ReadFile(kind.files, "examples/"+e.file)
			if err != nil {
				t.Fatal(err)
			}
			lintExample(t, kind, e.file, text)
		}
		files, err := fs.ReadDir(kind.files, "examples")
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if filepath.Ext(f.Name()) != ".txt" && !slices.Contains(listed, f.Name()) {
				t.Errorf("%s: examples/%s is not on the page", kind.title, f.Name())
			}
		}
	}
}

// A header with options has an example, and every header example is written as its kind reads it.
//   - A shared example also passes `source lint` as each kind that shows it, so a form only one of them takes is caught.
func TestHeaderExamples(t *testing.T) {
	for _, kind := range headerKinds() {
		headers := map[string]notation.Header{} // by the file that holds its examples
		for _, h := range kind.headers() {
			headers[headerExampleFile(h.Key)] = h
		}
		found := map[string]bool{}
		for _, folder := range []fs.FS{kind.shared, kind.files} {
			if folder == nil {
				continue
			}
			paths, err := fs.Glob(folder, "examples/*.txt")
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range paths {
				h, ok := headers[path]
				if !ok {
					t.Errorf("%s: %s matches no header", kind.title, path)
					continue
				}
				found[path] = true
				text, err := fs.ReadFile(folder, path)
				if err != nil {
					t.Fatal(err)
				}
				for _, example := range strings.Split(string(text), "\n---\n") {
					checkHeaderExample(t, kind, h.Key, example)
					if folder == kind.shared {
						lintExample(t, kind, "shared.sh", []byte("#!/bin/bash\n"+example+"\n\ntrue\n"))
					}
				}
			}
		}
		for path, h := range headers {
			if len(h.Options) > 0 && !found[path] {
				t.Errorf("%s %s: has options and no example", kind.title, h.Key)
			}
		}
	}
}

// checkHeaderExample checks one example of key: it holds that header, and each of its lines decodes for the kind.
func checkHeaderExample(t *testing.T, kind headerKind, key, example string) {
	t.Helper()
	var keys []string
	for _, h := range kind.headers() {
		keys = append(keys, h.Key)
	}
	holds := false
	for _, line := range notation.Scan([]byte(example)) {
		holds = holds || line.Key == key
		if !slices.Contains(keys, line.Key) {
			t.Errorf("%s: an example of %s has %s, which this kind does not read", kind.title, key, line.Key)
		}
	}
	if !holds {
		t.Errorf("%s: an example of %s does not hold it:\n%s", kind.title, key, example)
	}
	var header any = kind.header
	if key == autoupdate.Key {
		header = autoupdate.UpdateHeader{} // the reader of the kind ignores it, so the updater's checks its options
	}
	warns, err := notation.DecodeHeader([]byte(example), reflect.New(reflect.TypeOf(header)).Interface())
	if err != nil || len(warns) > 0 {
		t.Errorf("%s: an example of %s: %v %v\n%s", kind.title, key, err, warns, example)
	}
}

func TestCliUsageAlignsASecondLine(t *testing.T) {
	c := &cobra.Command{Use: "tool [a]\n  tool --b <c>"}
	if got, want := cliUsage(c), "tool [a]\ntool --b <c>"; got != want {
		t.Errorf("cliUsage = %q, want %q", got, want)
	}
}

func TestCliFlagSectionTitles(t *testing.T) {
	var titles []string
	for _, group := range cliFlagSections("Flags:\n  --a   A\n\nBuild Flags:\n  --b   B\n\nPack Flags (default: some.key):\n  --c   C\n") {
		titles = append(titles, group.title)
	}
	want := []string{"Flags", "Build flags", "Pack flags (default: some.key)"}
	if !slices.Equal(titles, want) {
		t.Errorf("titles = %q, want %q", titles, want)
	}
}

func TestCliFlagTableTakesADigit(t *testing.T) {
	group := cliFlagSections("Flags:\n  -1, --one   One per line\n")[0]
	if got := group.markdown(); !strings.Contains(got, "| `-1, --one` | One per line |") {
		t.Errorf("markdown = %q, want a table row", got)
	}
}
