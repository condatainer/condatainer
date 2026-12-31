package server

import (
	"context"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// slurmClient is a Slurm that is present and gives state for every job.
type slurmClient struct {
	model.Client
	state model.JobState
}

func (slurmClient) Kind() *model.Kind { return scheduler.KindOf(model.SchedulerSLURM) }

func (c slurmClient) States(_ context.Context, ids []model.JobID) (map[model.JobID]model.JobState, error) {
	return map[model.JobID]model.JobState{ids[0]: c.state}, nil
}

// A job that a signal stopped goes back to the queue, starts on another node and is served there.
func TestWatcherFollowsAJobThatRunsAgain(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Cleanup(func() { scheduler.SetActiveScheduler(nil) })
	scheduler.SetActiveScheduler(slurmClient{state: model.JobRunning})
	const id = "igv-1"
	write := func(ev helper.StateEvent) {
		t.Helper()
		if err := helper.AppendEvent(id, ev); err != nil {
			t.Fatal(err)
		}
	}
	addActiveRun(t, id, "pending", helper.StateEvent{Type: "start", Node: "n1"}, helper.StateEvent{Type: "ready", Node: "n1"})
	w := newWatcher(&srv{ctx: context.Background(), brokers: newBrokerRegistry(), proxies: newProxyRegistry(nil)})
	w.prePopulateDone()
	want := func(step, status, node string) {
		t.Helper()
		if r := helper.HistoryEntryForID(id); r.Status != status || r.Node != node {
			t.Errorf("%s: %s on %q, want %s on %q", step, r.Status, r.Node, status, node)
		}
	}

	stop := 130
	write(helper.StateEvent{Type: "done", ExitCode: &stop, Stopped: true})
	w.pollHelper(id)
	want("stopped", "running", "n1")
	w.applySchedResult(schedResult{id: id, asked: time.Now(), state: model.JobRunning})
	want("still ending", "running", "n1")
	w.applySchedResult(schedResult{id: id, asked: time.Now(), state: model.JobPending})
	want("in the queue again", "pending", "")

	write(helper.StateEvent{Type: "start", Node: "n2"})
	w.pollHelper(id)
	want("started again", "starting", "n2")
	w.applySchedResult(schedResult{id: id, asked: time.Now().Add(-time.Minute), state: model.JobPending})
	want("an answer from before the start", "starting", "n2")
	write(helper.StateEvent{Type: "ready", Node: "n2.addr"})
	w.pollHelper(id)
	want("ready again", "running", "n2")
	if w.info[id].node != "n2.addr" {
		t.Errorf("the tunnel dials %q", w.info[id].node)
	}

	// Closed as gone, it is taken up again when its job starts after all.
	w.applySchedResult(schedResult{id: id, asked: time.Now(), state: model.JobNotFound})
	want("gone", "failed", "n2")
	write(helper.StateEvent{Type: "start", Node: "n3", Ts: time.Now().Add(time.Minute)})
	if err := helper.UpdateHistoryStatus(id, "failed", time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	w.reopenEnded()
	want("started after its end", "starting", "n3")
	if _, held := w.info[id]; !held {
		t.Error("the helper is not watched again")
	}
}
