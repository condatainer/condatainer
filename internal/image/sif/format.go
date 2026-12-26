package sif

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/condatainer/condatainer/internal/utils"
)

// ErrNotSIF marks a file that is not a Singularity image.
var ErrNotSIF = errors.New("not SIF")

// CheckFormat returns nil for a SIF image, else why it cannot be used.
//   - The error reads on from the path, as in "base.sif is not SIF".
//   - Only the start of the header is read, so a file that is cut short later passes.
func CheckFormat(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("cannot be read: %w", utils.WithoutPath(err))
	}
	defer f.Close()

	header := make([]byte, magicOffset+magicLen)
	if _, err := io.ReadFull(f, header); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("cannot be read: %w", utils.WithoutPath(err))
	}
	if !HasMagic(header) {
		return fmt.Errorf("is %w", ErrNotSIF)
	}
	return nil
}
