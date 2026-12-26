package container

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/image/ext3"
	"github.com/condatainer/condatainer/internal/image/sif"
	"github.com/condatainer/condatainer/internal/image/squashfs"
	"github.com/condatainer/condatainer/internal/utils"
)

// cachedInstalledOverlays caches the result of the last InstalledOverlays scan.
// Nil means the cache is cold or has been invalidated.
var cachedInstalledOverlays map[string]string

// InstalledOverlays maps every installed overlay name to its highest-priority
// copy, plus the bare-name alias of each <base>/<name> image. Cached for the
// process; call InvalidateInstalledOverlaysCache after installing a new image.
func InstalledOverlays() (map[string]string, error) {
	if cachedInstalledOverlays != nil {
		return cachedInstalledOverlays, nil
	}
	scan, err := image.ScanOverlays(image.ScanOptions{Aliases: true})
	if err != nil {
		// Resolution feeds container launch, so an unreadable image directory is
		// reported rather than silently resolving to a shorter list.
		return nil, err
	}
	overlays := image.FirstPaths(scan)
	slog.Default().Debug("found installed overlays", "count", len(overlays))
	cachedInstalledOverlays = overlays
	return overlays, nil
}

// InvalidateInstalledOverlaysCache clears the cached overlay map so the next call
// to InstalledOverlays rescans the image directories.
func InvalidateInstalledOverlaysCache() {
	cachedInstalledOverlays = nil
}

// ResolveOverlayPaths makes each overlay path absolute and checks that it exists, keeping a :ro or :rw suffix.
//   - It takes paths only. A name is resolved to its path before it comes here.
//   - An absolute path to an existing file is taken whatever its extension, and so is a staging directory.
//   - Every overlay that is not there is listed in one error.
func ResolveOverlayPaths(inputs []string) ([]string, error) {
	if len(inputs) == 0 {
		return nil, nil
	}

	resolved := make([]string, 0, len(inputs))
	var missing []string
	for _, entry := range inputs {
		if entry == "" {
			continue
		}

		// Check for :ro or :rw suffix and strip it temporarily for path resolution
		var suffix string
		pathToResolve := entry
		if strings.HasSuffix(entry, ":ro") {
			suffix = ":ro"
			pathToResolve = strings.TrimSuffix(entry, ":ro")
		} else if strings.HasSuffix(entry, ":rw") {
			suffix = ":rw"
			pathToResolve = strings.TrimSuffix(entry, ":rw")
		}

		// A staging directory is what exec.CreateCondaOverlay mounts.
		if filepath.IsAbs(pathToResolve) && (utils.FileExists(pathToResolve) || (utils.DirExists(pathToResolve) && utils.IsWritableLayer(pathToResolve))) {
			resolved = append(resolved, pathToResolve+suffix)
			continue
		}

		if utils.IsOverlay(pathToResolve) || utils.IsSif(pathToResolve) {
			absPath, err := filepath.Abs(pathToResolve)
			if err != nil {
				return nil, fmt.Errorf("failed to normalize overlay path %s: %w", pathToResolve, err)
			}
			if err := utils.CheckFile(absPath); errors.Is(err, utils.ErrFileNotFound) {
				missing = append(missing, pathToResolve)
				continue
			} else if err != nil {
				return nil, fmt.Errorf("overlay file %s %w", absPath, err)
			}
			resolved = append(resolved, absPath+suffix)
			continue
		}

		missing = append(missing, pathToResolve)
	}
	if len(missing) > 0 {
		return nil, missingOverlayError(missing)
	}

	return resolved, nil
}

// CheckFormat refuses an overlay file whose content is not what its extension says: a .sqf holds SquashFS, an .img ext3 and a .sif SIF.
//   - The error reads on from the path, as in "bwa.sqf is not SquashFS".
//   - A staging directory and a file that is not there have nothing to check here.
func CheckFormat(overlay string) error {
	path := cleanOverlayPath(overlay)
	if !utils.FileExists(path) || utils.DirExists(path) {
		return nil
	}
	switch {
	case utils.IsImg(path):
		return ext3.CheckFormat(path)
	case utils.IsSqf(path):
		return squashfs.CheckFormat(path)
	case utils.IsSif(path):
		return sif.CheckFormat(path)
	}
	return nil
}

// missingOverlayError lists the overlays that are not there, each as it was given.
//   - A missing .img that pairs with a snapshot (LookupSnapshot) names it. The read-only .sqf is never mounted in its place.
func missingOverlayError(missing []string) error {
	lines := []string{"missing overlays:"}
	for _, overlay := range missing {
		line := "  - " + overlay
		if abs, err := filepath.Abs(overlay); err == nil && utils.IsImg(overlay) {
			if snapshot := LookupSnapshot(abs).Path; snapshot != "" {
				line += "  (its snapshot " + filepath.Base(snapshot) + " exists)"
			}
		}
		lines = append(lines, line)
	}
	return errors.New(strings.Join(lines, "\n"))
}
