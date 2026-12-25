package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/config"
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
