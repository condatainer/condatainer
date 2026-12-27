package helper

import (
	"errors"
	"fmt"
	"path/filepath"
	"syscall"
	"time"

	"github.com/condatainer/condatainer/internal/image/producer"
	"github.com/condatainer/condatainer/internal/nodeproc"
	"github.com/condatainer/condatainer/internal/utils"
)

// ErrOtherHost marks a headless helper that runs on a different host than the
// caller, so its process cannot be signalled from here.
var ErrOtherHost = errors.New("helper runs on another host")

// ErrStarting marks a headless helper that has not recorded its process yet, so there is nothing to signal.
var ErrStarting = errors.New("the helper is still starting; stop it again in a minute")

// Liveness is what a headless helper's lock file says about its wrapper.
type Liveness int

const (
	// LivenessUnknown: no usable record, so nothing is claimed either way.
	LivenessUnknown Liveness = iota
	// LivenessAlive: the wrapper's holder process still has the lock.
	LivenessAlive
	// LivenessGone: the lock was recorded and has since been released.
	LivenessGone
)

// LockFilePath returns the lock file a headless helper's wrapper holds.
func LockFilePath(id string) string {
	return filepath.Join(StateDir(id), "lock")
}

// HoldLock creates path, takes an exclusive lock on it and records info. The
// lock lasts until the returned handle is closed or the process exits.
func HoldLock(path string, info producer.Info) (*utils.FileLock, error) {
	if err := producer.Acquire(path, producer.Info{}); err != nil && !errors.Is(err, syscall.EEXIST) {
		return nil, err
	}
	var lock *utils.FileLock
	var err error
	// A liveness probe holds a shared lock for an instant; wait it out.
	for i := 0; i < 20; i++ {
		if lock, err = utils.AcquireFileLock(path, true); !errors.Is(err, utils.ErrLockConflict) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		return nil, err
	}
	if err := producer.Overwrite(path, info); err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}

// HeadlessLiveness reports whether a headless helper's wrapper is still
// running, judged by its lock file, which is visible from every host. The
// recorded owner is returned when there is one.
func HeadlessLiveness(id string) (Liveness, producer.Info) {
	path := LockFilePath(id)
	probe, err := utils.AcquireFileLock(path, false)
	if errors.Is(err, utils.ErrLockConflict) {
		info, _ := producer.Read(path)
		return LivenessAlive, info
	}
	if err != nil {
		return LivenessUnknown, producer.Info{}
	}
	probe.Close()
	// Free and never written: the holder has not started yet.
	if info, err := producer.Read(path); err == nil && info.PID > 0 {
		return LivenessGone, info
	}
	return LivenessUnknown, producer.Info{}
}

// lockRecordWait is how long after its start a headless helper may have no lock record yet, or one a network disk does not show here.
const lockRecordWait = time.Minute

// KillHeadlessProcess sends SIGTERM to the process group of the headless helper's wrapper, which is its session leader.
//   - The wrapper's TERM trap records done and exits.
//   - It refuses a helper owned by another host, and one that is still starting.
//   - A process that is no longer the wrapper is left alone, and the helper counts as stopped.
func KillHeadlessProcess(r *HelperRun) error {
	info, err := producer.Read(LockFilePath(r.ID))
	if err != nil || info.PID <= 0 {
		if time.Since(r.StartedAt) < lockRecordWait {
			return ErrStarting
		}
		return fmt.Errorf("helper %s has no lock record", r.ID)
	}
	if host := producer.Hostname(); info.Node != host {
		return fmt.Errorf("%w: %s runs on %s, this is %s; stop it from there",
			ErrOtherHost, r.ID, producer.ShortName(info.Node), producer.ShortName(host))
	}
	wrapper := nodeproc.Proc{PID: info.PID, Command: "/" + r.ID + "/" + wrapperName}
	if !wrapper.RunsHere() {
		return nil
	}
	return syscall.Kill(-info.PID, syscall.SIGTERM)
}
