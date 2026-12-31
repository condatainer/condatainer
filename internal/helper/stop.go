package helper

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// ErrNoScheduler is returned by StopRun for a scheduled run when no scheduler
// is available to cancel it.
var ErrNoScheduler = errors.New("no scheduler available")

// ErrCancelUnconfirmed marks a scheduled run whose cancel did not finish.
var ErrCancelUnconfirmed = errors.New("the cancel did not finish; the job may still be running")

// StopRun asks a helper run to stop.
//   - A scheduled job is cancelled through the scheduler. A failed cancel counts when the scheduler says the job is gone. Any other failure wraps ErrCancelUnconfirmed.
//   - A headless one gets SIGTERM to its process group. A failure other than ErrOtherHost and ErrStarting means the process may already be gone.
//
// StopKeepsRun tells a caller whether the run stays active after an error.
func StopRun(ctx context.Context, r *HelperRun) error {
	if r.Headless() {
		return KillHeadlessProcess(r)
	}
	sched := scheduler.JobScheduler(r.Runner)
	if sched == nil {
		return fmt.Errorf("%w: %w for job %s", ErrCancelUnconfirmed, ErrNoScheduler, r.JobID)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := model.CancelOne(ctx, sched, r.JobID)
	if err == nil {
		return nil
	}
	// A failed cancel is a success when the scheduler says the job is gone.
	if state, serr := model.StateOf(ctx, sched, r.JobID); serr == nil && state.Gone() {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrCancelUnconfirmed, err)
}

// StopKeepsRun reports whether a StopRun error leaves the run active: the
// helper is on another host or still starting, or the scheduler did not confirm the cancel.
func StopKeepsRun(err error) bool {
	return errors.Is(err, ErrOtherHost) || errors.Is(err, ErrStarting) || errors.Is(err, ErrCancelUnconfirmed)
}
