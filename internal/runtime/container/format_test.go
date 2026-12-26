package container

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/testenv"
)

// ext3Header is the start of an ext3 image: its magic number and the journal feature.
func ext3Header() []byte {
	b := make([]byte, 2048)
	binary.LittleEndian.PutUint16(b[1080:], 0xEF53)
	binary.LittleEndian.PutUint32(b[1116:], 0x4)
	return b
}

func TestCheckFormatComparesContentWithTheExtension(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name, suffix string
		content      []byte
		want         string // "" is accepted
	}{
		{"a.img", "", ext3Header(), ""},
		{"b.ext3", ":ro", ext3Header(), ""},
		{"a.sqf", "", []byte(testenv.SquashFSHeader), ""},
		{"junk.img", "", []byte("junk"), "is not ext3"},
		{"typed.img", ":rw", []byte("junk"), "is not ext3"},
		{"squash.img", "", []byte(testenv.SquashFSHeader), "is not ext3"},
		{"ext3.sqf", "", ext3Header(), "is not SquashFS"},
		{"root.sif", "", append(make([]byte, 32), "SIF_MAGIC\x00"...), ""},
		{"junk.sif", "", []byte("junk"), "is not SIF"},
	} {
		path := filepath.Join(dir, tc.name)
		if err := os.WriteFile(path, tc.content, 0o600); err != nil {
			t.Fatal(err)
		}
		err := CheckFormat(path + tc.suffix)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || err.Error() != tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
	for _, path := range []string{dir, filepath.Join(dir, "gone.img")} {
		if err := CheckFormat(path); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}
