package helper

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler"
)

// cancelScheduler answers CancelJob with err. The embedded interface is nil,
// so a call to any other method fails the test loudly.
type cancelScheduler struct {
	scheduler.Scheduler
	err error
}

func (c cancelScheduler) CancelJob(context.Context, string) error { return c.err }

func TestStopRunScheduled(t *testing.T) {
	t.Cleanup(func() { scheduler.SetActiveScheduler(nil) })
	run := &HelperRun{ID: "demo-1", JobID: "42", Runner: "SLURM"}
	timeout := &scheduler.TimeoutError{Scheduler: "SLURM", Operation: "cancel-job", Timeout: 30 * time.Second}

	scheduler.SetActiveScheduler(cancelScheduler{})
	if err := StopRun(context.Background(), run); err != nil {
		t.Errorf("a cancelled job: %v; want nil", err)
	}

	scheduler.SetActiveScheduler(cancelScheduler{err: timeout})
	err := StopRun(context.Background(), run)
	if !errors.Is(err, ErrCancelUnconfirmed) || !errors.Is(err, timeout) || !StopKeepsRun(err) {
		t.Errorf("a timed-out cancel: %v; want unconfirmed, wrapping the timeout, run kept", err)
	}

	scheduler.SetActiveScheduler(nil)
	err = StopRun(context.Background(), run)
	if !errors.Is(err, ErrCancelUnconfirmed) || !errors.Is(err, ErrNoScheduler) || !StopKeepsRun(err) {
		t.Errorf("no scheduler: %v; want unconfirmed, no scheduler, run kept", err)
	}
}

// A headless run whose process is gone is still closed out.
func TestStopRunHeadlessGone(t *testing.T) {
	err := StopRun(context.Background(), &HelperRun{ID: "no-lock-1", Runner: "local"})
	if err == nil || StopKeepsRun(err) {
		t.Errorf("headless run with no lock: %v; want an error that does not keep the run", err)
	}
}
