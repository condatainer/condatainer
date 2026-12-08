package catalog

import (
	"bytes"
	"compress/gzip"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/lifecycle"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
)

const needs99 = "#MIN_VERSION: 99.0\n"

// asRelease sets the running client's release for one test.
func asRelease(t *testing.T, version string) {
	t.Helper()
	old := lifecycle.Client
	lifecycle.Client = version
	t.Cleanup(func() { lifecycle.Client = old })
}

// A recipe for a newer client is passed over for an older version, and named as passed over.
func TestANewerRecipeIsPassedOver(t *testing.T) {
	asRelease(t, "1.0.0")
	cat := openSources(t, dirSource(t, map[string]string{
		"samtools/1.0": "#DESC: old\n",
		"samtools/9.9": needs99,
	}))
	res, found, err := cat.SolveName(t.Context(), nil, "", "samtools")
	if !found || err != nil || res.Name != "samtools/1.0" {
		t.Fatalf("SolveName = %+v, %v, %v; want samtools/1.0", res, found, err)
	}
	want, err := module.ParseDep("samtools")
	if err != nil {
		t.Fatal(err)
	}
	if name, release, ok := cat.Passed(t.Context(), "", want, res.Name); !ok || name != "samtools/9.9" || release != "99.0" {
		t.Errorf("Passed = %q, %q, %v", name, release, ok)
	}
	exact, err := module.ParseDep("samtools/1.0")
	if err != nil {
		t.Fatal(err)
	}
	if name, _, ok := cat.Passed(t.Context(), "", exact, res.Name); ok {
		t.Errorf("a name written in full passed over %q", name)
	}
}

// A name only a newer recipe answers is refused with the release, written in full, bare, partial or under the distro. No later source and no conda answers.
func TestANameOnlyANewerRecipeAnswersIsRefused(t *testing.T) {
	asRelease(t, "1.0.0")
	cat := openSources(t,
		dirSource(t, map[string]string{"samtools/9.9": needs99, "ubuntu24/igv/9.9": needs99,
			"bcftools-template": needs99 + "#TARGET: bcftools/{{version}}\n#PH: version:9.9\n"}),
		dirSource(t, map[string]string{"samtools/9.9": "#DESC: theirs\n"}),
	)
	for typed, named := range map[string]string{
		"samtools/9.9": "samtools/9.9",
		"samtools":     "samtools/9.9",
		"samtools/9":   "samtools/9.9",
		"igv":          "ubuntu24/igv/9.9",
		"bcftools":     "bcftools",
		"bcftools/1.0": "bcftools/1.0",
	} {
		_, found, err := cat.SolveName(t.Context(), nil, "ubuntu24", typed)
		want := named + " needs CondaTainer 99.0 or newer; this is 1.0.0"
		if found || !errors.Is(err, ErrSkippedRecipe) || !errors.Is(err, notation.ErrNewer) || err.Error() != want {
			t.Errorf("SolveName(%q) = %v, %v; want %q", typed, found, err, want)
		}
	}
	for _, typed := range []string{"bioconda::samtools/9.9", "bioconda::bcftools"} {
		if _, found, err := cat.SolveName(t.Context(), nil, "ubuntu24", typed); found || err != nil {
			t.Errorf("SolveName(%q) = %v, %v; a channel name is left to conda", typed, found, err)
		}
	}
}

// A list shows a recipe for a newer client with what it needs, and not a later source's recipe under its name.
func TestListShowsANewerRecipe(t *testing.T) {
	asRelease(t, "1.0.0")
	cat := openSources(t,
		dirSource(t, map[string]string{"samtools/9.9": needs99 + "#DESC: mine\n"}),
		dirSource(t, map[string]string{"samtools/9.9": "#DESC: theirs\n"}),
	)
	l := cat.List(t.Context())["samtools/9.9"]
	if l.Needs != "99.0" || l.Entry.Description != "mine" || l.Source != cat[0] {
		t.Errorf("List = %+v", l)
	}
	if _, ok := cat.Entries(t.Context())["samtools/9.9"]; ok {
		t.Error("Entries offers a recipe this client is too old for")
	}
}

// serveIndex serves a collection holding only a recipe index and returns its URL.
func serveIndex(t *testing.T, index string) string {
	t.Helper()
	var packed bytes.Buffer
	zw := gzip.NewWriter(&packed)
	if _, err := zw.Write([]byte(index)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/"+RecipeIndex {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(packed.Bytes())
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// An index entry for a newer client is skipped without its deps, ph or arch being decoded.
func TestHTTPSourceSkipsANewerEntry(t *testing.T) {
	asRelease(t, "1.0.0")
	cat := openSources(t, serveIndex(t, `{"schema_version":1,"recipes":{
		"new/1.0":{"path":"recipes/new/1.0","min_version":"99.0","deps":{"a":1},"ph":"x","arch":7},
		"old/1.0":{"path":"recipes/old/1.0","min_version":"0.9"}}}`))
	entries, err := cat[0].Entries(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var skipped []string
	for _, s := range cat[0].Skipped {
		skipped = append(skipped, s.Key)
	}
	if len(entries) != 1 || entries["old/1.0"] == nil || !slices.Equal(skipped, []string{"new/1.0"}) {
		t.Errorf("entries = %v, skipped = %v", entries, skipped)
	}
	if _, _, err := cat.Lookup(t.Context(), "new/1.0"); err == nil || !strings.Contains(err.Error(), "needs CondaTainer 99.0") {
		t.Errorf("Lookup = %v", err)
	}
}

// A local build below the minimum is not stopped.
func TestALocalBuildKeepsANewerRecipe(t *testing.T) {
	asRelease(t, "1.0.0+abc")
	cat := openSources(t, dirSource(t, map[string]string{"samtools/9.9": needs99}))
	if e := cat.Entries(t.Context())["samtools/9.9"]; e == nil || e.MinVersion != "99.0" {
		t.Errorf("entry = %+v, want it offered with its minimum", e)
	}
}
