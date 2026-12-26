package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image/freeze"
	"github.com/condatainer/condatainer/internal/image/tool"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
)

// An address narrows the check to the entries it names, and one that names none
// is an error rather than an empty success.
func TestScanToValidate(t *testing.T) {
	images, err := config.GetWritableImagesDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(images, "store")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) }) //nolint:errcheck
	for _, name := range []string{"star--2.7@aaaaaaaaaaaa.sqf", "star--2.7@bbbbbbbbbbbb.sqf", "igv--2@cccccccccccc.sqf"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("bad"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for address, want := range map[string]int{"": 3, "star/2.7": 2, "star/2.7@aaaa": 1} {
		report, err := scanToValidate(address, nil)
		if err != nil || len(report.Issues) != want {
			t.Errorf("%q: %d entries, %v, want %d", address, len(report.Issues), err, want)
		}
	}
	for _, address := range []string{"star/2.8", "star/2.7@dddd", "star/2.7@", "star/2.7@xyz"} {
		if _, err := scanToValidate(address, nil); err == nil {
			t.Errorf("%q was accepted", address)
		}
	}
}

// Only a payload that matches, or has no key to match, passes. A check that could
// not run is worded apart from a mismatch.
func TestPrintValidationCountsFailures(t *testing.T) {
	results := map[string]error{
		"match":    nil,
		"no key":   fmt.Errorf("%w: a.sqf", freeze.ErrNoPayloadKey),
		"mismatch": fmt.Errorf("%w: b.sqf", freeze.ErrPayloadMismatch),
		"damaged":  utils.Refuse(tool.ErrCorrupt, "c.sqf is damaged"),
		"no tool":  errors.New("squashfuse not found"),
	}
	found := store.Report{Issues: []store.Issue{{Path: "bad.sqf", Error: "unreadable"}}}
	for path := range results {
		found.Candidates = append(found.Candidates, store.Candidate{Path: path, Root: "/images"})
	}
	if got := printValidation(found, nil); got != 1 {
		t.Errorf("without payloads %d failed, want the unverified entry", got)
	}
	if got := printValidation(found, func(path string) error { return results[path] }); got != 4 {
		t.Errorf("with payloads %d failed, want 4", got)
	}
	mismatch, _ := payloadStatus(results["mismatch"])
	if unchecked, _ := payloadStatus(results["no tool"]); unchecked == mismatch {
		t.Errorf("both are worded %q", mismatch)
	}
}
