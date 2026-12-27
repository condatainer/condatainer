package lock

import (
	"context"
	"path/filepath"

	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/utils"
)

// holdDir holds the file a writer locks. A dot directory is ignored by cnt-lock/.gitignore.
const holdDir = ".lock"

// LoadForWrite reads a project's lock for a command that changes and publishes it.
//   - It holds the project as Hold does, until the returned file lock is closed.
//   - The lock is read once it is held, so it has what another command wrote.
func LoadForWrite(ctx context.Context, root string) (*Lock, *utils.FileLock, error) {
	held, err := Hold(ctx, root)
	if err != nil {
		return nil, nil, err
	}
	l, err := Load(root)
	if err != nil {
		held.Close() //nolint:errcheck
		return nil, nil, err
	}
	return l, held, nil
}

// Hold keeps out every other command that changes what cnt-lock/ holds, until the returned file lock is closed, and waits while one is running.
//   - A caller reads what it changes after this.
//   - A caller that asks a question asks it first.
func Hold(ctx context.Context, root string) (*utils.FileLock, error) {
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
	held, err := utils.WaitLockOpenFile(ctx, file, true, func() {
		logging.FromContext(ctx).Info("Waiting for another command that is changing this project", "kind", "note")
	})
	if err != nil {
		file.Close() //nolint:errcheck
		return nil, err
	}
	utils.RefreshDir(Dir(root))
	utils.RefreshDir(ProvenancePath(root))
	return held, nil
}
