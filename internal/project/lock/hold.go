package lock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/utils"
)

// holdDir holds the file a writer locks. A dot directory is ignored by cnt-lock/.gitignore.
const holdDir = ".lock"

// holdPoll is how often a waiting writer tries again.
const holdPoll = 100 * time.Millisecond

// LoadForWrite reads a project's lock for a command that changes and publishes it.
//   - It keeps out every other such command until the returned file lock is closed, and waits while one is running.
//   - The lock is read once it is held, so it has what that command wrote.
//   - A caller that asks a question asks it first.
func LoadForWrite(ctx context.Context, root string) (*Lock, *utils.FileLock, error) {
	held, err := hold(ctx, root)
	if err != nil {
		return nil, nil, err
	}
	refresh(Dir(root))
	refresh(ProvenancePath(root))
	l, err := Load(root)
	if err != nil {
		held.Close() //nolint:errcheck
		return nil, nil, err
	}
	return l, held, nil
}

// refresh opens dir, which makes NFS ask the server what it holds.
//   - Without it, a file another machine has just created can look absent here.
//   - A dir that is not there has nothing to refresh.
func refresh(dir string) {
	if f, err := os.Open(dir); err == nil {
		f.Close() //nolint:errcheck
	}
}

func hold(ctx context.Context, root string) (*utils.FileLock, error) {
	dir := filepath.Join(Dir(root), holdDir)
	if err := utils.MkdirAllShared(dir); err != nil {
		return nil, err
	}
	if err := EnsureIgnore(root); err != nil {
		return nil, err
	}
	file, err := utils.CreateFileWritable(filepath.Join(dir, "write"))
	if err != nil {
		return nil, err
	}
	for waiting := false; ; waiting = true {
		held, err := utils.LockOpenFile(file, true)
		if err == nil {
			return held, nil
		}
		if !errors.Is(err, utils.ErrLockConflict) {
			file.Close() //nolint:errcheck
			return nil, err
		}
		if !waiting {
			logging.FromContext(ctx).Info("Waiting for another command that is changing this project", "kind", "note")
		}
		select {
		case <-ctx.Done():
			file.Close() //nolint:errcheck
			return nil, ctx.Err()
		case <-time.After(holdPoll):
		}
	}
}
