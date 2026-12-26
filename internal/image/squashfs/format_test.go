package squashfs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckFormat(t *testing.T) {
	for _, tc := range []struct {
		content string
		ok      bool
	}{
		{"hsqs and the rest", true},
		{"", false},
		{"hs", false},
		{"junk file", false},
	} {
		path := filepath.Join(t.TempDir(), "a.sqf")
		if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
			t.Fatal(err)
		}
		err := CheckFormat(path)
		if tc.ok && err != nil || !tc.ok && !errors.Is(err, ErrNotSquashFS) {
			t.Errorf("%q: err = %v, want ok = %v", tc.content, err, tc.ok)
		}
	}
	if err := CheckFormat(filepath.Join(t.TempDir(), "gone.sqf")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing file: err = %v", err)
	}
}
