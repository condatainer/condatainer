package utils

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

// lockPoll is how often a waiting writer tries a held lock again.
const lockPoll = 100 * time.Millisecond

// updateWait bounds how long UpdateFile waits for another writer.
const updateWait = 10 * time.Second

// WaitLockOpenFile is LockOpenFile that waits while another holder has the lock, until ctx ends.
//   - onWait, when not nil, is called once, before the first wait.
//   - A deadline that passes returns the held lock's error, which wraps ErrLockConflict. A cancelled ctx returns its own.
//   - On an error the caller still owns f.
func WaitLockOpenFile(ctx context.Context, f *os.File, write bool, onWait func()) (*FileLock, error) {
	for waiting := false; ; waiting = true {
		lock, err := LockOpenFile(f, write)
		if err == nil || !errors.Is(err, ErrLockConflict) {
			return lock, err
		}
		if !waiting && onWait != nil {
			onWait()
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, err
			}
			return nil, ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}

// RefreshDir opens dir, which makes NFS ask the server what it holds.
//   - Without it, a file another machine has just created can look absent here.
//   - A dir that is not there has nothing to refresh.
func RefreshDir(dir string) {
	if f, err := os.Open(dir); err == nil {
		f.Close() //nolint:errcheck
	}
}

// UpdateFile changes the content of the file at path, and keeps every change when several commands do so at once.
//   - change gets the current content, empty for a new file, and returns the new one. It may run only while the file is held.
//   - The file is replaced in one step, so a reader sees the old content or the new. A new file is empty until then.
//   - An error, or content that change leaves as it was, writes nothing and leaves no new file.
//   - perm is for a new file. An existing one keeps the bits of its mode that perm has. Both are shared with the group as ShareWithParentGroup does.
//   - A symlink is followed, and a target that is missing is created. A file held for longer than updateWait wraps ErrLockConflict.
func UpdateFile(path string, perm os.FileMode, change func(old []byte) ([]byte, error)) error {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	} else if path, err = FollowLinks(path); err != nil {
		return err
	}
	held, created, err := lockCurrentFile(path, perm)
	if err != nil {
		return err
	}
	defer held.Close() //nolint:errcheck

	old, err := io.ReadAll(held.file)
	if err != nil {
		return err
	}
	data, err := change(old)
	if err != nil || bytes.Equal(old, data) {
		if created && len(old) == 0 {
			os.Remove(path) //nolint:errcheck
		}
		return err
	}
	info, err := held.file.Stat()
	if err != nil {
		return err
	}
	err = replaceFile(path, data, info.Mode().Perm()&perm)
	if err != nil && created {
		os.Remove(path) //nolint:errcheck
	}
	return err
}

// lockCurrentFile opens the file at path, creating it when it is missing, and locks it for writing.
//   - A lock belongs to the file, not to its name. A file that was replaced during the wait is let go, and the new one is locked instead.
//   - created reports that this call made the file.
func lockCurrentFile(path string, perm os.FileMode) (held *FileLock, created bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), updateWait)
	defer cancel()
	for ctx.Err() == nil {
		RefreshDir(filepath.Dir(path))
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if errors.Is(err, fs.ErrNotExist) {
			f, err = os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, perm)
			if errors.Is(err, fs.ErrExist) {
				continue
			}
			created = err == nil
		} else {
			created = false
		}
		if err != nil {
			return nil, false, withHomeHint(err, path)
		}
		lock, err := WaitLockOpenFile(ctx, f, true, nil)
		if err == nil && isCurrent(f, path) {
			return lock, created, nil
		}
		f.Close() //nolint:errcheck
		// NFS answers ESTALE for a file that another machine replaced.
		if err != nil && !errors.Is(err, unix.ESTALE) && ctx.Err() == nil {
			return nil, false, err
		}
	}
	return nil, false, fmt.Errorf("cannot change %s: %w", path, ErrLockConflict)
}

// isCurrent reports whether path still names the open file f.
//   - It opens path instead of only looking at it, since NFS asks the server on an open.
func isCurrent(f *os.File, path string) bool {
	named, err := os.Open(path)
	if err != nil {
		return false
	}
	defer named.Close() //nolint:errcheck
	a, errA := f.Stat()
	b, errB := named.Stat()
	return errA == nil && errB == nil && os.SameFile(a, b)
}

// replaceFile writes data to a new file beside path and renames it over path.
func replaceFile(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return withHomeHint(err, path)
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // gone after the rename
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return withHomeHint(err, path)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	ShareWithParentGroup(path)
	return nil
}
