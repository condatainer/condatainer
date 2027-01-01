package build

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/runtime/apptainer"
)

// chownBatch is how many paths one chown gets, well below the limit of a command line.
const chownBatch = 500

// ownSandbox gives the entries of sandbox that another user owns to the user of the build.
//   - Such entries exist when the user has a subuid range. They cannot be read for packing or removed.
//   - It runs the image's own chown with the user mapping of the build, and does nothing when every entry is the user's.
func ownSandbox(ctx context.Context, bin apptainer.Bin, sandbox string) error {
	foreign, err := foreignEntries(sandbox, os.Getuid())
	if err != nil {
		return err
	}
	logging.FromContext(ctx).Debug("entries of another user in the build", "count", len(foreign))
	for paths := range slices.Chunk(foreign, chownBatch) {
		err := apptainer.Exec(ctx, sandbox, append([]string{"chown", "-R", "-h", "0", "--"}, paths...), &apptainer.ExecOptions{
			Bin:              bin,
			NoInheritedBinds: true,
			Additional:       []string{"--fakeroot", "--writable", "--contain", "--no-home"},
			Stdin:            strings.NewReader(""),
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// foreignEntries returns the entries below root that uid does not own, as paths inside root. What a returned directory holds is not listed.
func foreignEntries(root string, uid int) ([]string, error) {
	var foreign []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(stat.Uid) == uid {
			return nil
		}
		foreign = append(foreign, strings.TrimPrefix(path, root))
		if d.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
	return foreign, err
}
