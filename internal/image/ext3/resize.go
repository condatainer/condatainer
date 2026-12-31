package ext3

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/condatainer/condatainer/internal/image/tool"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// Resize adjusts the size of an existing ext3 overlay image to newSizeMB.
//   - It holds the exclusive lock from the first check to the last step, and fails if the image is in use.
//   - Flow: fsck, grow and allocate the file if growing, resize2fs to the exact target, shrink the file if shrinking, fsck, allocate or reserve again.
//   - Sizes are compared against the ext3 filesystem, not the container file's byte size, since the two can diverge.
//   - Once resize2fs starts, a stop takes effect only after the resize is done.
//   - sparse leaves the image sparse. Otherwise blocks are pre-allocated to the new size, as Create does.
//   - Without fallocate only the part added by growing is filled with zeros, before resize2fs writes its tables there. A filesystem is never overwritten.
//   - A file that cannot be allocated for growing goes back to its old size.
//   - Space that resize2fs gives back while growing is reserved again. Once the image has its new size, a failure to reserve is a warning, since the image is sound.
//   - Growing always leaves a hole (os.Truncate), so without allocation a write can hit ENOSPC while the filesystem reports space free.
//   - Allocation runs in both directions and on a no-op resize. fallocate is idempotent, so it costs nothing on an allocated image.
func Resize(ctx context.Context, imagePath string, newSizeMB int, sparse bool) error {
	if err := tool.CheckDependencies([]string{"resize2fs"}); err != nil {
		return err
	}

	absPath, err := filepath.Abs(imagePath)
	if err != nil {
		return fmt.Errorf("failed to resolve path %s: %w", imagePath, err)
	}

	lock, err := lockForWrite(absPath)
	if err != nil {
		return err
	}
	defer lock.Close()

	info, err := os.Stat(absPath)
	if err != nil {
		return fmt.Errorf("failed to stat %s: %w", absPath, err)
	}
	currentFileBytes := info.Size()
	newSizeBytes := int64(newSizeMB) * 1024 * 1024

	// Current filesystem size from the superblock (block count × block size).
	stats, err := GetStats(absPath)
	if err != nil {
		return err
	}
	fsBytes := stats.TotalBlocks * stats.BlockSize

	log := logging.FromContext(ctx)

	name := filepath.Base(absPath)
	newSize := units.FormatSize(newSizeBytes)

	// No-op only when both filesystem and file already match the target. Still
	// allocate: resizing to the current size is how an existing sparse image is
	// filled in without changing its size.
	if fsBytes == newSizeBytes && currentFileBytes == newSizeBytes {
		log.Info(fmt.Sprintf("%s is already %s", name, newSize))
		if !sparse {
			return AllocateOverlay(ctx, absPath, newSizeMB, newSizeBytes)
		}
		return nil
	}

	// Reject a shrink below current usage up front — cheap, works on a dirty fs
	// (no fsck). resize2fs still enforces the exact minimum later.
	if newSizeBytes < fsBytes {
		if usedBytes, _ := stats.Usage(); newSizeBytes < usedBytes {
			return fmt.Errorf("cannot shrink %s to %s: it already holds %s",
				name, newSize, units.FormatSize(usedBytes))
		}
	}

	log.Info(fmt.Sprintf("Resizing %s from %s to %s", name, units.FormatSize(fsBytes), newSize))

	// resize2fs refuses to run unless the filesystem was force-checked first.
	repaired, err := checkLocked(ctx, absPath, true)
	if err != nil {
		return err
	}
	if repaired {
		log.Info(fmt.Sprintf("Found errors in %s and repaired them", name))
	}

	// Grow the file first so resize2fs has room to expand into.
	if newSizeBytes > currentFileBytes {
		if err := os.Truncate(absPath, newSizeBytes); err != nil {
			return fmt.Errorf("failed to expand file: %w", err)
		}
		if !sparse {
			if err := AllocateOverlay(ctx, absPath, newSizeMB, currentFileBytes); err != nil {
				return errors.Join(err, os.Truncate(absPath, currentFileBytes))
			}
		}
	}

	// Resize the filesystem to the exact target (handles grow and shrink).
	action := "expand"
	if newSizeBytes < fsBytes {
		action = "shrink"
	}
	log.Debug(fmt.Sprintf("%s to %s", action, newSize))
	sizeArg := fmt.Sprintf("%dM", newSizeMB)
	told := context.AfterFunc(ctx, func() { log.Warn("Stopping after the resize of " + name + " is done") })
	defer told()
	ctx = context.WithoutCancel(ctx)
	if err := tool.RunCommandToEnd(ctx, action, absPath, "resize2fs", "-p", absPath, sizeArg); err != nil {
		return err
	}

	// Shrink the file down to reclaim the freed space.
	if newSizeBytes < currentFileBytes {
		if err := os.Truncate(absPath, newSizeBytes); err != nil {
			return fmt.Errorf("failed to truncate file: %w", err)
		}
	}

	if _, err := checkLocked(ctx, absPath, true); err != nil {
		return err
	}

	// The whole file is filesystem now, so nothing may be zeroed.
	if !sparse {
		var err error
		if newSizeBytes > currentFileBytes {
			err = ReserveAgain(absPath)
		} else {
			err = AllocateOverlay(ctx, absPath, newSizeMB, newSizeBytes)
		}
		if err != nil {
			log.Warn(fmt.Sprintf("Could not %v. The image is sound, but a write in it can fail when the disk is full", err))
		}
	}

	log.Info(fmt.Sprintf("Resized %s to %s", name, newSize), "kind", "success")
	return nil
}
