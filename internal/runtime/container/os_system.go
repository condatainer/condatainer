package container

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/image/squashfs"
)

// mixedSystems warns about each os overlay of layers that holds another Linux system than the lowest one.
//   - Nothing is read with fewer than two os overlays.
//   - An overlay that names no system is skipped.
func mixedSystems(layers []string) []Diagnostic {
	var paths []string
	for _, layer := range layers {
		if path := cleanOverlayPath(layer); isOsOverlay(path) && !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	if len(paths) < 2 {
		return nil
	}
	systems := make([]*squashfs.OSInfo, len(paths))
	var wg sync.WaitGroup
	for i, path := range paths {
		wg.Go(func() { systems[i] = squashfs.GetOSInfoAt(path, 0) })
	}
	wg.Wait()

	var diagnostics []Diagnostic
	first := -1
	for i, system := range systems {
		switch {
		case system == nil || system.ID == "":
		case first < 0:
			first = i
		case systemKey(system) != systemKey(systems[first]):
			diagnostics = append(diagnostics, Diagnostic{
				Level: "warn",
				Message: fmt.Sprintf("%s is %s, but %s is %s. Programs may not start.",
					overlayLabel(paths[i]), systemName(system), overlayLabel(paths[first]), systemName(systems[first])),
			})
		}
	}
	return diagnostics
}

// systemKey is equal for two systems whose programs run on each other's libraries: one distribution and version.
// Red Hat and its rebuilds count as one distribution, and only their major version counts.
func systemKey(o *squashfs.OSInfo) string {
	if o.ID == "rhel" || slices.Contains(o.IDLike, "rhel") {
		major, _, _ := strings.Cut(o.VersionID, ".")
		return "rhel " + major
	}
	return o.ID + " " + o.VersionID
}

// systemName is the system as a message shows it, such as "Ubuntu 24.04".
func systemName(o *squashfs.OSInfo) string {
	name := o.Name
	if name == "" {
		name = o.ID
	}
	return strings.TrimSpace(name + " " + o.VersionID)
}

// overlayLabel is the overlay as a user names it: the name of an installed one, the filename of another.
func overlayLabel(path string) string {
	if inImageDir(path) {
		return image.InstalledName(path)
	}
	return filepath.Base(path)
}
