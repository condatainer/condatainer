package cmd

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/fatih/color"
)

// A listing is one record per entry with its layout and keys, and an entry that
// could not be trusted is a problem.
func TestStoreListDoc(t *testing.T) {
	c := storeCandidate(t, t.TempDir())
	doc := storeListDoc(store.Report{
		Candidates: []store.Candidate{c},
		Issues:     []store.Issue{{Path: "/images/store/bad.sqf", Error: "keys do not regenerate"}},
	})
	if len(doc.Overlays) != 1 || len(doc.Problems) != 1 {
		t.Fatalf("doc = %+v", doc)
	}
	got := doc.Overlays[0]
	if got.Name != "star/2.7.11b" || got.Layout != store.LayoutStored || got.Path != c.Path || got.Size != 3 ||
		got.Keys == nil || got.Keys.Identity != c.Identity || got.Keys.Equiv != c.Equiv {
		t.Errorf("record = %+v", got)
	}
	if p := doc.Problems[0]; p.Name != "/images/store/bad.sqf" || p.Message != "keys do not regenerate" {
		t.Errorf("problem = %+v", p)
	}
}

// Every build is marked except the one its plain name resolves to.
func TestStoreMark(t *testing.T) {
	const near = "/user/star--2.7.sqf"
	for _, tc := range []struct {
		path   string
		layout store.Layout
		want   string
	}{
		{near, store.LayoutFlat, ""},
		{"/root/star--2.7.sqf", store.LayoutFlat, "  (shadowed)"},
		{"/user/store/star--2.7@aaaaaaaaaaaa.sqf", store.LayoutStored, "  (store)"},
	} {
		if got := storeMark(store.Candidate{Path: tc.path, Layout: tc.layout}, near); got != tc.want {
			t.Errorf("%s: mark = %q, want %q", tc.path, got, tc.want)
		}
	}
}

// The keys are grey and the name and mark are not. Without color the address is
// whole and the equivalence keys line up.
func TestStoreRow(t *testing.T) {
	previous := color.NoColor
	t.Cleanup(func() { color.NoColor = previous })
	c := store.Candidate{Name: "star/2.7",
		Identity: meta.KeyRef{SHA256: strings.Repeat("a", 64)}, Equiv: meta.KeyRef{SHA256: strings.Repeat("e", 64)}}

	color.NoColor = true
	if got, want := storeRow(c, "  (store)", 32), "star/2.7@aaaaaaaaaaaa  (store)    eeeeeeee"; got != want {
		t.Errorf("plain row = %q, want %q", got, want)
	}
	dated := c
	dated.Created = time.Date(2026, 9, 23, 12, 0, 0, 0, time.Local)
	if got, want := storeRow(dated, "", 23), "star/2.7@aaaaaaaaaaaa    eeeeeeee  2026-09-23 12:00"; got != want {
		t.Errorf("dated row = %q, want %q", got, want)
	}
	color.NoColor = false
	want := "star/2.7" + utils.StyleDim("@aaaaaaaaaaaa") + "  (store)    " + utils.StyleDim("eeeeeeee")
	if got := storeRow(c, "  (store)", 32); got != want {
		t.Errorf("colored row = %q, want %q", got, want)
	}
}

// A nearer directory comes first whatever its path, and the builds of a name stay
// together with the plain-name one first and the others newest first.
func TestSortStoreList(t *testing.T) {
	at := func(root, name string, layout store.Layout, path string) store.Candidate {
		return store.Candidate{Root: root, Name: name, Layout: layout, Path: root + path}
	}
	got := []store.Candidate{
		at("/z", "zlib/1", store.LayoutFlat, "/zlib--1.sqf"),
		at("/a", "star/2", store.LayoutFlat, "/star--2.sqf"),
		at("/a", "zlib/1", store.LayoutFlat, "/zlib--1.sqf"),
		at("/a", "star/2", store.LayoutStored, "/store/star--2@a.sqf"),
		at("/a", "star/2", store.LayoutStored, "/store/star--2@b.sqf"),
		at("/a", "star/2", store.LayoutStored, "/store/star--2@c.sqf"),
	}
	got[4].Created = time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	got[5].Created = time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	want := []store.Candidate{got[0], got[1], got[5], got[4], got[3], got[2]}
	sortStoreList(got)
	if !slices.Equal(got, want) {
		t.Errorf("order = %+v", got)
	}
}

// A search takes part of a name, several terms, a wildcard or a name without its
// distro. --equiv takes one full name.
func TestStoreListSearch(t *testing.T) {
	images, err := config.GetWritableImagesDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(images, "store")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) }) //nolint:errcheck
	for _, name := range []string{"star--2.7", "grch38--star--2.7", "igv--2", "ubuntu24--base"} {
		if err := os.WriteFile(filepath.Join(dir, name+"@aaaaaaaaaaaa.sqf"), []byte("bad"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	settingstest.Override(t, "default_distro", "ubuntu24")

	for _, tc := range []struct {
		terms []string
		want  int
	}{
		{nil, 4},
		{[]string{"star"}, 2},
		{[]string{"star", "grch38"}, 1},
		{[]string{"star/2.7", "igv/2"}, 2},
		{[]string{"star*"}, 1},
		{[]string{"^base$"}, 1},
		{[]string{"salmon"}, 0},
	} {
		if got := searchBuilds(tc.terms, nil); len(got.Issues) != tc.want {
			t.Errorf("%q: %d builds, want %d", tc.terms, len(got.Issues), tc.want)
		}
	}
	for _, args := range [][]string{nil, {"star"}, {"star/2.7", "igv/2"}} {
		if _, err := equivalentBuilds(args, "aa", nil); err == nil || !strings.Contains(err.Error(), "full name") {
			t.Errorf("%q: err = %v, want one asking for a full name", args, err)
		}
	}
}
