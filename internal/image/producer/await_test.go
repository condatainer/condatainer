package producer

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

func TestAwaitReturnsWhenNothingHolds(t *testing.T) {
	target := filepath.Join(t.TempDir(), "demo.sqf")
	for _, state := range []string{"missing", "abandoned"} {
		if state == "abandoned" {
			if err := Acquire(Path(target), Info{}); err != nil {
				t.Fatal(err)
			}
		}
		if waited, err := Await(t.Context(), Path(target), target); waited || err != nil {
			t.Errorf("%s lock: waited %v, err %v", state, waited, err)
		}
	}
}

func TestAwaitWaitsForARunningHolder(t *testing.T) {
	previous := AwaitInterval
	AwaitInterval = time.Millisecond
	t.Cleanup(func() { AwaitInterval = previous })
	target := filepath.Join(t.TempDir(), "demo.sqf")
	guard, err := AcquireLocal(target)
	if err != nil {
		t.Fatal(err)
	}

	cancelled, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := Await(cancelled, Path(target), target); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("held lock: err = %v, want a deadline", err)
	}

	time.AfterFunc(20*time.Millisecond, func() { guard.Release() }) //nolint:errcheck
	if waited, err := Await(t.Context(), Path(target), target); !waited || err != nil {
		t.Fatalf("released lock: waited %v, err %v", waited, err)
	}
}

// jobScheduler answers for every job with one state.
type jobScheduler struct {
	model.Client
	state model.JobState
}

func (jobScheduler) Kind() *model.Kind { return scheduler.KindOf(model.SchedulerSLURM) }

func (s jobScheduler) States(_ context.Context, ids []model.JobID) (map[model.JobID]model.JobState, error) {
	return map[model.JobID]model.JobState{ids[0]: s.state}, nil
}

// A job that has to start first can take days, so only one that started is waited for.
func TestAwaitWaitsOnlyForAJobThatStarted(t *testing.T) {
	previous, active := AwaitInterval, scheduler.ActiveScheduler()
	AwaitInterval = time.Millisecond
	t.Cleanup(func() { AwaitInterval = previous; scheduler.SetActiveScheduler(active) })
	target := filepath.Join(t.TempDir(), "demo.sqf")
	if err := Acquire(Path(target), Info{Runner: "SLURM", JobID: "77"}); err != nil {
		t.Fatal(err)
	}
	for state, want := range map[model.JobState]error{
		model.JobPending: ErrProducing, model.JobHeld: ErrProducing,
		model.JobRunning: context.DeadlineExceeded, model.JobSuspended: context.DeadlineExceeded,
	} {
		scheduler.SetActiveScheduler(jobScheduler{state: state})
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		if _, err := Await(ctx, Path(target), target); !errors.Is(err, want) {
			t.Errorf("a %s job: err = %v, want %v", state, err, want)
		}
		cancel()
	}
}
