package squashfs

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/condatainer/condatainer/internal/utils"
)

// magic marks a SquashFS superblock, little-endian, at the start of the file.
var magic = []byte("hsqs")

// ErrNotSquashFS marks a file that is not a SquashFS image.
var ErrNotSquashFS = errors.New("not SquashFS")

// HasMagic reports whether a header begins a SquashFS image.
func HasMagic(header []byte) bool { return bytes.HasPrefix(header, magic) }

// CheckFormat returns nil for a SquashFS image, else why it cannot be used.
//   - The error reads on from the path, as in "bwa.sqf is not SquashFS".
//   - Only the first bytes are read, so a file that is cut short later passes.
func CheckFormat(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("cannot be read: %w", utils.WithoutPath(err))
	}
	defer f.Close()

	header := make([]byte, len(magic))
	if _, err := io.ReadFull(f, header); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("cannot be read: %w", utils.WithoutPath(err))
	}
	if !HasMagic(header) {
		return fmt.Errorf("is %w", ErrNotSquashFS)
	}
	return nil
}
