package image

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/utils"
)

// ScanOptions selects what ScanOverlays walks and how it keys the result.
type ScanOptions struct {
	Dirs []string // search paths; nil means config.GetImageSearchPaths()

	// Aliases also keys a <base>/<name> image by its bare <name>. Off by
	// default: a dependency or a removal names an image exactly.
	Aliases bool
}

// ListDir returns the overlay files directly in dir, sorted by name.
//   - A directory that is not there has none.
//   - The error reads as a sentence that starts with the directory.
func ListDir(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("%s cannot be read: %w", dir, utils.WithoutPath(err))
	}
	var paths []string
	for _, entry := range entries {
		if !entry.IsDir() && utils.IsOverlay(entry.Name()) {
			paths = append(paths, filepath.Join(dir, entry.Name()))
		}
	}
	return paths, nil
}

// InstalledName is the name an overlay file answers to: samtools--1.21.sqf is samtools/1.21.
func InstalledName(path string) string {
	base := filepath.Base(path)
	return DecodeArtifactName(strings.TrimSuffix(base, filepath.Ext(base)))
}

// ScanOverlays walks the image search paths and returns every installed overlay
// keyed by normalized name (samtools--1.21.sqf → "samtools/1.21"), with its
// copies in search order. The error names every unreadable directory, and the map holds the rest.
func ScanOverlays(opts ScanOptions) (map[string][]string, error) {
	dirs := opts.Dirs
	if dirs == nil {
		dirs = config.GetImageSearchPaths()
	}

	var alias string
	if opts.Aliases {
		if base := config.ResolvedDefaultDistro(); base != "" {
			alias = base + "/"
		}
	}

	overlays := make(map[string][]string)
	var errs []error
	for _, dir := range dirs {
		paths, err := ListDir(dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, path := range paths {
			name := InstalledName(path)
			overlays[name] = append(overlays[name], path)
			if bare, ok := strings.CutPrefix(name, alias); alias != "" && ok && bare != "" {
				overlays[bare] = append(overlays[bare], path)
			}
		}
	}
	return overlays, errors.Join(errs...)
}

// FirstPaths reduces a scan to the highest-priority copy of each overlay.
func FirstPaths(scan map[string][]string) map[string]string {
	paths := make(map[string]string, len(scan))
	for name, copies := range scan {
		if len(copies) > 0 {
			paths[name] = copies[0]
		}
	}
	return paths
}

// Names reduces a scan to the set of installed overlay names.
func Names(scan map[string][]string) map[string]bool {
	names := make(map[string]bool, len(scan))
	for name := range scan {
		names[name] = true
	}
	return names
}
