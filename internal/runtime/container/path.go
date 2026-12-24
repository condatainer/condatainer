package container

import (
	"strings"

	"github.com/condatainer/condatainer/internal/utils"
)

// FormatOverlayMount formats an overlay path for Apptainer's --overlay.
//   - A writable layer is the bare path when writable, else path:ro. A .sqf is always path:ro.
//   - A :ro on the path is kept. A :rw is dropped: Apptainer mounts a bare writable layer read-write, and reads anything after the path but :ro as part of the file name.
//   - Any other file is passed as it is.
func FormatOverlayMount(path string, writable bool) string {
	if strings.HasSuffix(path, ":ro") {
		return path
	}
	if bare, ok := strings.CutSuffix(path, ":rw"); ok {
		return bare
	}
	if utils.IsWritableLayer(path) {
		if writable {
			return path
		}
		return path + ":ro"
	}
	if utils.IsSqf(path) {
		return path + ":ro"
	}
	return path
}

// mountsWritable reports whether a writable layer is mounted writable: a :ro or :rw on the path decides, else writable.
func mountsWritable(overlay string, writable bool) bool {
	if strings.HasSuffix(overlay, ":ro") {
		return false
	}
	return writable || strings.HasSuffix(overlay, ":rw")
}

// BuildPathEnv constructs the PATH environment variable from the overlays,
// lowest layer first, so the last one is searched first:
// anything ContributesBin() (an app, or a mounted conda environment) puts
// <prefix>/bin on PATH, every other type nothing, deduplicated by prefix —
// a writable .img and its paired env.sqf snapshot both claim EnvPrefix, but
// merge into the one physical directory at mount time, so it needs only one
// PATH entry. MPI_DIR's bin/ is prepended when set.
func BuildPathEnv(overlays []string) string {
	// paths := []string{"/usr/sbin", "/usr/bin"}
	paths := []string{"$PATH"} // $PATH here is the PATH from the base image

	seen := map[string]bool{}
	for _, ov := range overlays {
		contribution, _ := resolveImage(cleanOverlayPath(ov))
		if !contribution.ContributesBin() || seen[contribution.Prefix] {
			continue
		}
		seen[contribution.Prefix] = true
		paths = append([]string{contribution.Prefix + "/bin"}, paths...)
	}

	// Last, so nothing in an image is shadowed by the bound executable.
	paths = append(paths, BoundExecDir)

	return strings.Join(paths, ":")
}
