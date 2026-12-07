package utils

import (
	"os"
	"path/filepath"
)

// EnsureTmpSubdir creates the leaf directory dir. The parent must already exist.
//   - An existing directory is accepted, so concurrent builds are safe.
//   - Under a world-writable parent such as /tmp the mode is 0700, so other users cannot read or list it.
//   - Otherwise it uses PermDir and ShareWithParentGroup, so a group-writable parent passes group-write down.
func EnsureTmpSubdir(dir string) error {
	if info, err := os.Stat(filepath.Dir(dir)); err == nil && info.Mode()&0002 != 0 {
		// Parent world-writable: keep the scratch private, don't share.
		if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
			return err
		}
		return nil
	}
	if err := os.Mkdir(dir, PermDir); err != nil && !os.IsExist(err) {
		return err
	}
	ShareWithParentGroup(dir)
	return nil
}
