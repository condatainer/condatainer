package build

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/utils"
)

// dependencyOverlays finds the overlay that provides each build dependency, or "" for one that is not installed.
//   - A name is the nearest copy of the installed release. A path is taken as a path.
func dependencyOverlays(dependencies []string) ([]string, error) {
	scan, err := image.ScanOverlays(image.ScanOptions{})
	if err != nil {
		return nil, err
	}
	installed := image.FirstPaths(scan)
	paths := make([]string, len(dependencies))
	for i, dep := range dependencies {
		if !module.IsPathDep(dep) {
			paths[i] = installed[module.Normalize(installedRelease(dep))]
			continue
		}
		path, err := filepath.Abs(dep)
		if err != nil {
			return nil, err
		}
		if err := utils.CheckFile(path); errors.Is(err, utils.ErrFileNotFound) {
			continue
		} else if err != nil {
			return nil, fmt.Errorf("dependency %s %w", path, err)
		}
		paths[i] = path
	}
	return paths, nil
}

// installedRelease names the overlay a #DEP: mounts: the newest installed release in its range, which is the one the plan built or chosen, else the dependency as written.
func installedRelease(raw string) string {
	if module.IsPathDep(raw) {
		return raw
	}
	dep, err := module.ParseDep(raw)
	if err != nil {
		return raw
	}
	if v := InstalledVersions(nil).Newest(dep); v != "" {
		return dep.Name + "/" + v
	}
	return raw
}
