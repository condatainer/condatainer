package utils

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// ErrTmpDirNotOwned is a private scratch directory that is a link, not a directory, or not the user's.
var ErrTmpDirNotOwned = errors.New("tmp directory is not a directory of yours")

// EnsurePrivateDir makes dir with mode 0700 for the user. Missing parents are made as MkdirAllShared makes them.
//   - An existing directory of the user's with a wider mode is set to 0700.
//   - A link, a file or a directory of another user is refused with ErrTmpDirNotOwned.
func EnsurePrivateDir(dir string) error {
	if err := MkdirAllShared(filepath.Dir(dir)); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%w: %s", ErrTmpDirNotOwned, dir)
	}
	if info.Mode().Perm() != 0o700 {
		return os.Chmod(dir, 0o700)
	}
	return nil
}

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
