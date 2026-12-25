package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/store"
)

// A promotion describes the build where it is now, and the demoted build where
// it went. A build that already answered to the name is skipped.
func TestPromotionDoc(t *testing.T) {
	root := t.TempDir()
	promoted := storeCandidate(t, root)
	flat := filepath.Join(root, "star--2.7.11b.sqf")
	if err := os.WriteFile(flat, []byte("sqf"), 0o644); err != nil {
		t.Fatal(err)
	}
	promoted.Path, promoted.Layout = flat, store.LayoutFlat
	demoted := store.Candidate{Name: "star/2.7.11b", Path: filepath.Join(root, "store", "star--2.7.11b@0123456789ab.sqf"), Root: root, Layout: store.LayoutStored,
		Identity: meta.KeyRef{Scheme: "script-identity-v1", SHA256: "0123456789ab"}}

	doc := promotionDoc(store.Promotion{Name: "star/2.7.11b", Promoted: promoted, Demoted: []store.Candidate{demoted},
		Shadows:    "/far/star--2.7.11b.sqf",
		ShadowedBy: store.Candidate{Path: "/near/star--2.7.11b.sqf"}})
	if doc.Outcome != report.OutcomeDone || doc.Overlay.Layout != store.LayoutFlat || doc.Overlay.Path != flat ||
		doc.Shadows != "/far/star--2.7.11b.sqf" || doc.ShadowedBy != "/near/star--2.7.11b.sqf" || doc.AlreadyCurrent {
		t.Errorf("promotion = %+v", doc)
	}
	if len(doc.Demoted) != 1 || doc.Demoted[0].Layout != store.LayoutStored || filepath.Base(doc.Demoted[0].Path) != "star--2.7.11b@0123456789ab.sqf" {
		t.Errorf("demoted = %+v", doc.Demoted)
	}

	if doc := promotionDoc(store.Promotion{Promoted: promoted, AlreadyFlat: true}); doc.Outcome != report.OutcomeSkipped ||
		!doc.AlreadyCurrent || doc.Demoted != nil {
		t.Errorf("already current = %+v", doc)
	}
}

// Builds are named by address, never by path or full key.
func TestReportPromotionNamesBuildsByAddress(t *testing.T) {
	build := func(path, digest string) store.Candidate {
		return store.Candidate{Name: "star/2.7", Path: path, Identity: meta.KeyRef{Scheme: "script-identity-v1", SHA256: strings.Repeat(digest, 64)}}
	}
	printed, _ := stderrOf(t, func() error {
		reportPromotion(store.Promotion{Name: "star/2.7", Promoted: build("/images/star--2.7.sqf", "a"),
			Demoted: []store.Candidate{build("/images/store/b.sqf", "b")}, ShadowedBy: build("/near/star--2.7.sqf", "c")})
		return nil
	})
	for _, want := range []string{"star/2.7@aaaaaaaaaaaa is now the default", "star/2.7@bbbbbbbbbbbb moved to the store.", "star/2.7 still resolves to star/2.7@cccccccccccc."} {
		if !strings.Contains(printed, want) {
			t.Errorf("output lacks %q:\n%s", want, printed)
		}
	}
	if strings.Contains(printed, "/images") || strings.Contains(printed, "/near") || strings.Contains(printed, "sha256") {
		t.Errorf("output names a path or a full key:\n%s", printed)
	}
}

func storeCandidate(t *testing.T, root string) store.Candidate {
	t.Helper()
	path := filepath.Join(root, "store", "star--2.7.11b@9f2c1ab4d3e8.sqf")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("sqf"), 0o644); err != nil {
		t.Fatal(err)
	}
	return store.Candidate{
		Name: "star/2.7.11b", Path: path, Root: root, Layout: store.LayoutStored, Size: 3,
		Identity: meta.KeyRef{Scheme: "script-identity-v1", SHA256: "9f2c1ab4d3e8"},
		Equiv:    meta.KeyRef{Scheme: "script-equiv-v1", SHA256: "e90d"},
	}
}
