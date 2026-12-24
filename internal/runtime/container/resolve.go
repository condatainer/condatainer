package container

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/module"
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
func ResolveOverlayPaths(inputs []string) ([]string, error) {
	if len(inputs) == 0 {
		return nil, nil
	}

	resolved := make([]string, 0, len(inputs))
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
				return nil, missingOverlayError(absPath)
			} else if err != nil {
				return nil, fmt.Errorf("overlay file %s %w", absPath, err)
			}
			resolved = append(resolved, absPath+suffix)
			continue
		}

		return nil, fmt.Errorf("overlay %s not found (searched: %v)", module.Normalize(pathToResolve), config.GetImageSearchPaths())
	}

	return resolved, nil
}

// missingOverlayError reports an overlay path that does not exist.
//   - Naming a specific .img is a request for a writable mount by that exact name, so substituting a read-only .sqf beside it would be a silent guess.
//   - When the .img would have paired with a snapshot (LookupSnapshot), the message names it and the two ways to proceed.
func missingOverlayError(absPath string) error {
	if !utils.IsImg(absPath) {
		return fmt.Errorf("overlay file %s not found", absPath)
	}
	lookup := LookupSnapshot(absPath)
	if lookup.Path == "" {
		return fmt.Errorf("overlay file %s not found", absPath)
	}
	return fmt.Errorf("overlay file %s not found; a snapshot %s exists here — `overlay create %s` to continue from it, or `exec -o %s` to run against it read-only",
		absPath, lookup.Path, filepath.Base(absPath), lookup.Path)
}
