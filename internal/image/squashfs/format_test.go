package squashfs

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/image/tool"
)

// archive is a file of length bytes whose header records size.
func archive(length int, size uint64) string {
	b := make([]byte, length)
	copy(b, magic)
	binary.LittleEndian.PutUint64(b[sizeOffset:], size)
	return string(b)
}

func TestCheckFormat(t *testing.T) {
	for _, tc := range []struct {
		content string
		ok      bool
	}{
		{archive(64, 64), true},
		{archive(64, 60), true},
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
	for _, content := range []string{archive(64, 65), "hsqs and no more"} {
		path := filepath.Join(t.TempDir(), "cut.sqf")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := CheckFormat(path); !errors.Is(err, tool.ErrCorrupt) {
			t.Errorf("a cut file of %d bytes: err = %v", len(content), err)
		}
	}
	if err := CheckFormat(filepath.Join(t.TempDir(), "gone.sqf")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing file: err = %v", err)
	}
}
