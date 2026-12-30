package producer

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// AwaitInterval is how often a held lock is looked at again. Tests shorten it.
var AwaitInterval = 5 * time.Second

// Await waits while a running process or job holds the lock at path, the lock of target, and reports whether it waited.
//   - A missing or abandoned lock, and this job's own, return at once. Nothing is removed.
//   - A queued job is a *ProducingError, since the wait could take hours.
//   - A holder that cannot be checked is an error.
func Await(ctx context.Context, path, target string) (waited bool, err error) {
	for {
		info, readErr := Read(path)
		if os.IsNotExist(readErr) {
			return waited, nil
		}
		if readErr != nil {
			info = Info{} // being written: whether it is held still tells
		}
		if job := currentJobID(); job != "" && info.JobID == job {
			return waited, nil
		}
		stale, state, err := IsStale(path, info)
		if stale {
			return waited, nil
		}
		if err != nil {
			return waited, fmt.Errorf("producer lock found at %s: %w", path, err)
		}
		held := &ProducingError{Target: target, Path: path, Info: info}
		if state == model.JobPending {
			return waited, held
		}
		if !waited {
			logging.FromContext(ctx).Info("Waiting: "+held.Error(), "kind", "note")
			waited = true
		}
		select {
		case <-ctx.Done():
			return waited, ctx.Err()
		case <-time.After(AwaitInterval):
		}
	}
}
