package helper

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// cancelScheduler is a SLURM that answers Cancel with err, and States with state and stateErr.
// The embedded interface is nil, so a call to any other method fails the test loudly.
type cancelScheduler struct {
	model.Client
	err      error
	state    model.JobState
	stateErr error
}

func (c cancelScheduler) Kind() *model.Kind {
	return scheduler.KindOf(model.SchedulerSLURM)
}

func (c cancelScheduler) Cancel(_ context.Context, ids []model.JobID) ([]model.CancelResult, error) {
	if c.err != nil {
		return nil, c.err
	}
	return []model.CancelResult{{ID: ids[0], Outcome: model.CancelSent}}, nil
}

func (c cancelScheduler) States(_ context.Context, ids []model.JobID) (map[model.JobID]model.JobState, error) {
	return map[model.JobID]model.JobState{ids[0]: c.state}, c.stateErr
}

func TestStopRunScheduled(t *testing.T) {
	t.Cleanup(func() { scheduler.SetActiveScheduler(nil) })
	run := &HelperRun{ID: "demo-1", JobID: "42", Runner: "SLURM"}
	timeout := &model.TimeoutError{Scheduler: "SLURM", Operation: "cancel-job", Timeout: 30 * time.Second}

	scheduler.SetActiveScheduler(cancelScheduler{})
	if err := StopRun(context.Background(), run); err != nil {
		t.Errorf("a cancelled job: %v; want nil", err)
	}

	scheduler.SetActiveScheduler(cancelScheduler{err: timeout, state: model.JobUnknown})
	err := StopRun(context.Background(), run)
	if !errors.Is(err, ErrCancelUnconfirmed) || !errors.Is(err, timeout) || !StopKeepsRun(err) {
		t.Errorf("a timed-out cancel: %v; want unconfirmed, wrapping the timeout, run kept", err)
	}

	// A failed cancel of a job the scheduler reports as gone is a stop.
	failed := errors.New("scancel exited 1")
	for _, gone := range []model.JobState{model.JobNotFound, model.JobSuccess, model.JobFailed, model.JobCancelled} {
		scheduler.SetActiveScheduler(cancelScheduler{err: failed, state: gone})
		if err := StopRun(context.Background(), run); err != nil {
			t.Errorf("a failed cancel of a gone job (%v): %v; want nil", gone, err)
		}
	}

	// A failed cancel of a job still there, or one the scheduler cannot answer for, keeps the run.
	for name, sched := range map[string]cancelScheduler{
		"running":     {err: failed, state: model.JobRunning},
		"unknown":     {err: failed, state: model.JobUnknown},
		"status fail": {err: failed, stateErr: errors.New("squeue failed")},
	} {
		scheduler.SetActiveScheduler(sched)
		err := StopRun(context.Background(), run)
		if !errors.Is(err, ErrCancelUnconfirmed) || !errors.Is(err, failed) || !StopKeepsRun(err) {
			t.Errorf("a failed cancel, job %s: %v; want unconfirmed, run kept", name, err)
		}
	}

	// A job of another scheduler type is not asked about here.
	scheduler.SetActiveScheduler(cancelScheduler{})
	other := &HelperRun{ID: "demo-2", JobID: "42", Runner: "PBS"}
	if err := StopRun(context.Background(), other); !errors.Is(err, ErrNoScheduler) || !StopKeepsRun(err) {
		t.Errorf("a PBS job on a SLURM host: %v; want no scheduler, run kept", err)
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
