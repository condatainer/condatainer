package build

import (
	"fmt"

	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/utils"
)

// dependencyOverlays resolves each build dependency to the overlay providing it,
// as read-only overlay specs ready to mount while the recipe runs.
func dependencyOverlays(dependencies []string) ([]string, error) {
	if len(dependencies) == 0 {
		return nil, nil
	}

	releases := make([]string, len(dependencies))
	for i, dep := range dependencies {
		releases[i] = installedRelease(dep)
	}
	depPaths, err := container.ResolveOverlayPaths(releases)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve dependency paths: %w", err)
	}

	overlays := make([]string, len(depPaths))
	for i, depPath := range depPaths {
		overlays[i] = depPath + ":ro"
	}
	return overlays, nil
}

// installedRelease names the overlay a #DEP: mounts: the newest installed release in its range, which is the one the plan built or chosen, else the dependency as written.
func installedRelease(raw string) string {
	if utils.IsPathDep(raw) {
		return raw
	}
	dep, err := utils.ParseDep(raw)
	if err != nil {
		return raw
	}
	if v := InstalledVersions(nil).Newest(dep); v != "" {
		return dep.Name + "/" + v
	}
	return raw
}
