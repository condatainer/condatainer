package squashfs

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/condatainer/condatainer/internal/image/tool"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// magic marks a SquashFS superblock, little-endian, at the start of the file.
var magic = []byte("hsqs")

// The superblock records the size of the archive, which the file is never shorter than.
const (
	sizeOffset = 40
	headerLen  = sizeOffset + 8
)

// ErrNotSquashFS marks a file that is not a SquashFS image.
var ErrNotSquashFS = errors.New("not SquashFS")

// HasMagic reports whether a header begins a SquashFS image.
func HasMagic(header []byte) bool { return bytes.HasPrefix(header, magic) }

// CheckFormat returns nil for a SquashFS image, else why it cannot be used.
//   - The error reads on from the path, as in "bwa.sqf is not SquashFS".
//   - A file shorter than the archive its header describes is tool.ErrCorrupt.
//   - Only the header is read, so damage inside the archive passes.
func CheckFormat(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("cannot be read: %w", utils.WithoutPath(err))
	}
	defer f.Close()

	header := make([]byte, headerLen)
	n, err := io.ReadFull(f, header)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("cannot be read: %w", utils.WithoutPath(err))
	}
	if !HasMagic(header) {
		return fmt.Errorf("is %w", ErrNotSquashFS)
	}
	if n < headerLen {
		return utils.Refuse(tool.ErrCorrupt, "is incomplete")
	}
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("cannot be read: %w", utils.WithoutPath(err))
	}
	if want := binary.LittleEndian.Uint64(header[sizeOffset:]); uint64(info.Size()) < want {
		return utils.Refuse(tool.ErrCorrupt, "is incomplete: %s of %s", units.FormatSize(info.Size()), units.FormatSize(int64(want)))
	}
	return nil
}
