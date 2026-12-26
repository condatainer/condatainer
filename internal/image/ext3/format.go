package ext3

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/condatainer/condatainer/internal/image/tool"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

const (
	superblockOffset = 1024
	stateOffset      = superblockOffset + 58
	magicExt         = 0xEF53
	stateValid       = 0x0001 // set by a clean unmount
	stateErrors      = 0x0002

	compatHasJournal = 0x4
	incompatExt3     = 0x2 | 0x4 | 0x10 // filetype, needs_recovery, meta_bg
	roCompatExt3     = 0x1 | 0x2 | 0x4  // sparse_super, large_file, btree_dir
)

// ErrNotExt3 marks a file that is not an ext3 image, the only writable format Apptainer mounts.
var ErrNotExt3 = errors.New("not ext3")

// superblock holds the first fields of an ext2, ext3 or ext4 superblock.
type superblock struct {
	_        uint32
	Blocks   uint32
	_        [4]uint32
	LogBlock uint32 // the block size is 1024 << LogBlock
	_        [7]uint32
	Magic    uint16
	State    uint16
	_        [8]uint32
	Compat   uint32
	Incompat uint32
	ROCompat uint32
}

// readSuperblock reads the superblock directly, so no tool runs and nothing is modified.
// A file with no ext filesystem in it is ErrNotExt3.
func readSuperblock(path string) (superblock, error) {
	var sb superblock
	f, err := os.Open(path)
	if err != nil {
		return sb, err
	}
	defer f.Close()

	err = binary.Read(io.NewSectionReader(f, superblockOffset, int64(binary.Size(sb))), binary.LittleEndian, &sb)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return sb, err
	}
	if err != nil || sb.Magic != magicExt {
		return sb, fmt.Errorf("%s is %w", filepath.Base(path), ErrNotExt3)
	}
	return sb, nil
}

// format names the filesystem by its features, with the limits Apptainer sets for ext3.
func (sb superblock) format() string {
	switch {
	case sb.Incompat&^incompatExt3 != 0, sb.ROCompat&^roCompatExt3 != 0:
		return "ext4"
	case sb.Compat&compatHasJournal == 0:
		return "ext2"
	}
	return "ext3"
}

// Format returns "ext2", "ext3" or "ext4" for an image file. Any other file is ErrNotExt3.
func Format(path string) (string, error) {
	sb, err := readSuperblock(path)
	if err != nil {
		return "", err
	}
	return sb.format(), nil
}

// size is the size in bytes of an ext3 filesystem.
func (sb superblock) size() int64 { return int64(sb.Blocks) << (10 + sb.LogBlock) }

// CheckFormat returns nil for an ext3 image, else why it cannot be used, with the format of an ext2 or ext4 one.
//   - The error reads on from the path, as in "data.img is ext4, not ext3".
//   - A file shorter than its filesystem is tool.ErrCorrupt.
func CheckFormat(path string) error {
	sb, err := readSuperblock(path)
	switch {
	case errors.Is(err, ErrNotExt3):
		return fmt.Errorf("is %w", ErrNotExt3)
	case err != nil:
		return fmt.Errorf("cannot be read: %w", utils.WithoutPath(err))
	case sb.format() != "ext3":
		return fmt.Errorf("is %s, %w", sb.format(), ErrNotExt3)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("cannot be read: %w", utils.WithoutPath(err))
	}
	if info.Size() < sb.size() {
		return utils.Refuse(tool.ErrCorrupt, "is incomplete: %s of %s", units.FormatSize(info.Size()), units.FormatSize(sb.size()))
	}
	return nil
}

// ShutDownCleanly reports whether the image's superblock says its last mount ended cleanly.
//   - A mounted image reports false while it is in use.
func ShutDownCleanly(path string) (bool, error) {
	sb, err := readSuperblock(path)
	if err != nil {
		return false, err
	}
	return sb.State&stateValid != 0 && sb.State&stateErrors == 0, nil
}
