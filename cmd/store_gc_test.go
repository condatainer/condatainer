package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/store"
)

// A collection that deleted writes removed and the bytes freed; a report writes
// would_remove. Ages and the grace are in seconds.
func TestWriteCollection(t *testing.T) {
	collected := &store.GCReport{
		Grace: 30 * 24 * time.Hour, Reclaimable: 1024,
		Collectable: []store.Collectable{{
			Path: "/images/store/old.sqf", Root: "/images", Name: "old/1", Size: 1024,
			Age: 2 * time.Hour, Basis: store.BasisCtime,
			Identity: meta.KeyRef{Scheme: "script-identity-v1", SHA256: "9f2c"},
		}},
		Retained: []store.Retained{{Path: "/images/store/young.sqf", Reason: "mtime is 1h old"}},
	}
	for _, applied := range []bool{false, true} {
		collected.Applied = applied
		var out bytes.Buffer
		if err := writeCollection(&out, collected); err != nil {
			t.Fatal(err)
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		key, sizeKey := "would_remove", "reclaimable"
		if applied {
			key, sizeKey = "removed", "reclaimed"
		}
		if _, ok := doc[key]; !ok || string(doc[sizeKey]) != "1024" || string(doc["grace"]) != "2592000" {
			t.Errorf("applied=%v: document = %s", applied, out.String())
		}
		var entries []report.Collected
		if err := json.Unmarshal(doc[key], &entries); err != nil || len(entries) != 1 {
			t.Fatalf("entries = %s, %v", doc[key], err)
		}
		if e := entries[0]; e.Name != "old/1" || e.Age != 7200 || e.Basis != "ctime" || e.Size != 1024 || e.Layout != store.LayoutStored {
			t.Errorf("entry = %+v", e)
		}
	}
}

// A grace of less than a day is refused, not read as the default.
func TestStoreGCRefusesGraceBelowOne(t *testing.T) {
	for _, days := range []string{"0", "-3"} {
		cmd := newStoreGCCmd()
		cmd.SetArgs([]string{"--grace=" + days})
		cmd.SetErr(io.Discard)
		if err := cmd.Execute(); err == nil || err.Error() != "--grace "+days+": must be at least 1" {
			t.Errorf("--grace %s: err = %v", days, err)
		}
	}
}

// A deletion that left an entry it was to take is an error that counts it. One kept for its age is not.
func TestNotDeleted(t *testing.T) {
	young := store.Retained{Path: "/images/store/young.sqf"}
	if err := notDeleted(&store.GCReport{Collectable: make([]store.Collectable, 2), Retained: []store.Retained{young}}); err != nil {
		t.Errorf("nothing failed: %v", err)
	}
	failed := store.Retained{Path: "/images/store/old.sqf", Failed: true}
	err := notDeleted(&store.GCReport{Collectable: make([]store.Collectable, 2), Retained: []store.Retained{young, failed}})
	if err == nil || err.Error() != "1 of 3 entries not deleted" {
		t.Errorf("err = %v", err)
	}
}

// The report goes directory by directory: what can be deleted, then what is kept and why.
func TestGCRows(t *testing.T) {
	ref := func(digest string) meta.KeyRef { return meta.KeyRef{SHA256: strings.Repeat(digest, 64)} }
	const day = 24 * time.Hour
	rows := gcRows(&store.GCReport{
		Dirs: []string{"/near", "/far"},
		Collectable: []store.Collectable{
			{Root: "/far", Name: "star/2.7", Identity: ref("a"), Size: 2048, Age: 45*day + 3*time.Hour, Basis: store.BasisAtime},
			{Root: "/near", Path: "/near/store/x.sqf.part", Staging: true, Age: 2 * day, Basis: store.BasisCtime},
		},
		Retained: []store.Retained{
			{Root: "/near", Name: "igv/2", Identity: ref("b"), Path: "/near/store/i.sqf", Reason: "/near/store/i.sqf is currently in use"},
			{Root: "/near", Name: "igv/1", Identity: ref("d"), Path: "/near/store/p.sqf", Reason: "/near/store/p.sqf is write-protected; chmod +w to allow changes"},
			{Root: "/near", Name: "igv/3", Identity: ref("c"), Age: 90 * time.Minute, Basis: store.BasisMtime, Reason: "mtime is 1h30m old"},
			{Path: "/near/store/bad.sqf", Reason: "keys do not match", Invalid: true},
		},
	})
	want := [][3]string{
		{"/near", "x.sqf.part", "can be deleted, last changed 2d ago"},
		{"/near", "igv/2@bbbbbbbbbbbb", "kept, currently in use"},
		{"/near", "igv/1@dddddddddddd", "kept, write-protected"},
		{"/near", "igv/3@cccccccccccc", "kept, last changed 1h ago"},
		{"/far", "star/2.7@aaaaaaaaaaaa", "can be deleted, last read 45d ago"},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %+v, want %d", rows, len(want))
	}
	for i, row := range rows {
		if got := [3]string{row.root, row.label, row.status}; got != want[i] {
			t.Errorf("row %d = %q, want %q", i, got, want[i])
		}
	}
}
