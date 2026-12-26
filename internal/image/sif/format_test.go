package sif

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
		{string(make([]byte, magicOffset)) + string(magic) + "and the rest", true},
		{"", false},
		{string(magic), false},
		{"junk file", false},
	} {
		path := filepath.Join(t.TempDir(), "a.sif")
		if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
			t.Fatal(err)
		}
		err := CheckFormat(path)
		if tc.ok && err != nil || !tc.ok && !errors.Is(err, ErrNotSIF) {
			t.Errorf("%q: err = %v, want ok = %v", tc.content, err, tc.ok)
		}
	}
	if err := CheckFormat(filepath.Join(t.TempDir(), "gone.sif")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing file: err = %v", err)
	}
}
