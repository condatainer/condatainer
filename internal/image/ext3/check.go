package ext3

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/image/tool"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/toolpath"
	"github.com/condatainer/condatainer/internal/utils"
)

var (
	// ErrNeedsRepair marks an image with errors that only Repair handles.
	ErrNeedsRepair = errors.New("has errors that need a full repair, which can lose files")
	// ErrCannotRepair marks an image that Repair could not mend.
	ErrCannotRepair = errors.New("cannot be repaired")
)

// CheckIntegrity runs a filesystem check (e2fsck) on the overlay image, makes the repairs that lose nothing, and reports whether there were any.
//   - Without force, an image marked clean is taken as clean and not looked into.
//   - It holds an exclusive lock while the check runs, and fails if the image is in use.
func CheckIntegrity(ctx context.Context, path string, force bool) (repaired bool, err error) {
	lock, err := lockForWrite(path)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	return checkLocked(ctx, path, force)
}

// lockForWrite takes the exclusive lock on the image, or says why it cannot.
func lockForWrite(path string) (*image.Lock, error) {
	lock, err := image.AcquireLock(path, true)
	if errors.Is(err, image.ErrInUse) {
		return nil, fmt.Errorf("%w: stop any running jobs using it first", err)
	}
	return lock, err
}

// checkLocked makes the repairs that lose nothing, on an image the caller already holds the exclusive lock on, and reports whether there were any.
// Errors it leaves are ErrNeedsRepair.
func checkLocked(ctx context.Context, path string, force bool) (repaired bool, err error) {
	args := []string{"-p"}
	if force {
		args = append(args, "-f")
	}
	code, err := runE2fsck(ctx, path, args...)
	if code&fsckUncorrected != 0 {
		return false, fmt.Errorf("%s %w.\nCopy it first, then run: condatainer overlay fscheck --repair %s",
			filepath.Base(path), ErrNeedsRepair, utils.ShellWord(path))
	}
	return code&fsckCorrected != 0, err
}

// RepairResult is what a full repair did.
type RepairResult struct {
	Repaired bool // It found errors.
	Lost     int  // Files and folders at the top of lost+found, which a container does not show.
	Unusable bool // The folder that holds the overlay's files is gone, so no container can mount it.
}

// Repair repairs every error in the image, also where that moves files to lost+found or drops them.
//   - It restores a damaged header from its backup in the image.
//   - An image that still has errors afterwards is ErrCannotRepair.
func Repair(ctx context.Context, path string) (RepairResult, error) {
	lock, err := lockForWrite(path)
	if err != nil {
		return RepairResult{}, err
	}
	defer lock.Close()

	logging.FromContext(ctx).Info("Repairing " + filepath.Base(path))
	code, err := runE2fsck(ctx, path, "-f", "-y")
	if code&(fsckUncorrected|fsckFailed) != 0 {
		return RepairResult{}, fmt.Errorf("%s %w", filepath.Base(path), ErrCannotRepair)
	}
	if err != nil {
		return RepairResult{}, err
	}

	debugfsPath, err := toolpath.Resolve("debugfs")
	if err != nil {
		return RepairResult{}, err
	}
	result := RepairResult{Repaired: code&fsckCorrected != 0}
	_, found, err := statInode(ctx, debugfsPath, path, UpperDir)
	if err != nil {
		return result, err
	}
	result.Unusable = !found
	inode, found, err := statInode(ctx, debugfsPath, path, "/lost+found")
	if err != nil || !found {
		return result, err
	}
	lost, err := listDirs(ctx, debugfsPath, path, []listing{{inode: inode}})
	result.Lost = len(lost)
	return result, err
}

// The bits of e2fsck's exit status.
const (
	fsckCorrected   = 1
	fsckUncorrected = 4
	fsckFailed      = 8
)

// runE2fsck runs e2fsck and returns its exit status. A status above fsckCorrected is an error too.
func runE2fsck(ctx context.Context, path string, args ...string) (code int, err error) {
	e2fsckPath, err := toolpath.Resolve("e2fsck")
	if err != nil {
		return 0, err
	}
	args = append(args, path)
	log := logging.FromContext(ctx)
	log.Debug("e2fsck " + strings.Join(args, " "))

	out, err := exec.CommandContext(ctx, e2fsckPath, args...).CombinedOutput()
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if len(out) > 0 {
		log.Debug("e2fsck output: " + string(out))
	}
	if err == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = max(exitErr.ExitCode(), 0)
	}
	if code == fsckCorrected {
		return code, nil
	}
	return code, &tool.Error{Op: "check integrity", Path: path, Tool: "e2fsck", Output: string(out), BaseErr: err}
}
