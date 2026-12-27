package helper

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler"
)

// cancelScheduler answers CancelJob with err and GetJobStatus with status and statusErr.
// The embedded interface is nil, so a call to any other method fails the test loudly.
type cancelScheduler struct {
	scheduler.Scheduler
	err       error
	status    scheduler.JobStatus
	statusErr error
}

func (c cancelScheduler) CancelJob(context.Context, string) error { return c.err }

func (c cancelScheduler) GetJobStatus(context.Context, string) (scheduler.JobStatus, error) {
	return c.status, c.statusErr
}

func TestStopRunScheduled(t *testing.T) {
	t.Cleanup(func() { scheduler.SetActiveScheduler(nil) })
	run := &HelperRun{ID: "demo-1", JobID: "42", Runner: "SLURM"}
	timeout := &scheduler.TimeoutError{Scheduler: "SLURM", Operation: "cancel-job", Timeout: 30 * time.Second}

	scheduler.SetActiveScheduler(cancelScheduler{})
	if err := StopRun(context.Background(), run); err != nil {
		t.Errorf("a cancelled job: %v; want nil", err)
	}

	scheduler.SetActiveScheduler(cancelScheduler{err: timeout, status: scheduler.JobStatusUnknown})
	err := StopRun(context.Background(), run)
	if !errors.Is(err, ErrCancelUnconfirmed) || !errors.Is(err, timeout) || !StopKeepsRun(err) {
		t.Errorf("a timed-out cancel: %v; want unconfirmed, wrapping the timeout, run kept", err)
	}

	// A failed cancel of a job the scheduler reports as gone is a stop.
	failed := errors.New("scancel exited 1")
	for _, gone := range []scheduler.JobStatus{scheduler.JobStatusDone, scheduler.JobStatusFailed} {
		scheduler.SetActiveScheduler(cancelScheduler{err: failed, status: gone})
		if err := StopRun(context.Background(), run); err != nil {
			t.Errorf("a failed cancel of a gone job (%v): %v; want nil", gone, err)
		}
	}

	// A failed cancel of a job still there, or one the scheduler cannot answer for, keeps the run.
	for name, sched := range map[string]cancelScheduler{
		"running":     {err: failed, status: scheduler.JobStatusRunning},
		"unknown":     {err: failed, status: scheduler.JobStatusUnknown},
		"status fail": {err: failed, statusErr: errors.New("squeue failed")},
	} {
		scheduler.SetActiveScheduler(sched)
		err := StopRun(context.Background(), run)
		if !errors.Is(err, ErrCancelUnconfirmed) || !errors.Is(err, failed) || !StopKeepsRun(err) {
			t.Errorf("a failed cancel, job %s: %v; want unconfirmed, run kept", name, err)
		}
	}

	scheduler.SetActiveScheduler(nil)
	err = StopRun(context.Background(), run)
	if !errors.Is(err, ErrCancelUnconfirmed) || !errors.Is(err, ErrNoScheduler) || !StopKeepsRun(err) {
		t.Errorf("no scheduler: %v; want unconfirmed, no scheduler, run kept", err)
	}
}

// A headless run with no lock record stays active only while it may still be starting.
func TestStopRunHeadlessWithNoLockRecord(t *testing.T) {
	run := &HelperRun{ID: "no-lock-1", Runner: "local", StartedAt: time.Now().Add(-time.Hour)}
	if err := StopRun(context.Background(), run); err == nil || StopKeepsRun(err) {
		t.Errorf("an old run: %v; want an error that does not keep the run", err)
	}
	run.StartedAt = time.Now()
	if err := StopRun(context.Background(), run); !errors.Is(err, ErrStarting) || !StopKeepsRun(err) {
		t.Errorf("a run just started: %v; want ErrStarting, run kept", err)
	}
}
