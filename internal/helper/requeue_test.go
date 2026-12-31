package helper

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// The last run of a job decides, with the scheduler where the events leave open whether the job runs again.
func TestRunningHelpersFollowsAJobThatRunsAgain(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Cleanup(func() { scheduler.SetActiveScheduler(nil) })
	failed, stop := 1, 130
	at := func(ago time.Duration) time.Time { return time.Now().Add(-ago) }
	start := StateEvent{Type: "start", Node: "n1", Ts: at(50 * time.Minute)}
	ready := StateEvent{Type: "ready", Node: "n1", Port: 9000, WalltimeSec: 3600, Ts: at(49 * time.Minute)}
	stopped := StateEvent{Type: "done", ExitCode: &stop, Stopped: true, Ts: at(30 * time.Minute)}
	again := StateEvent{Type: "start", Node: "n2", Ts: at(10 * time.Minute)}
	long := StateEvent{Type: "start", Node: "n1", Ts: at(2 * time.Hour)}
	running, pending := cancelScheduler{state: model.JobRunning}, cancelScheduler{state: model.JobPending}
	over, silent := cancelScheduler{state: model.JobCancelled}, cancelScheduler{stateErr: errors.New("no answer")}

	for name, tc := range map[string]struct {
		events       []StateEvent
		sched        model.Client
		status, node string
	}{
		"ready":                       {[]StateEvent{start, ready}, running, "running", "n1"},
		"stopped and queued again":    {[]StateEvent{start, ready, stopped}, pending, "pending", ""},
		"stopped and ending":          {[]StateEvent{start, ready, stopped}, running, "running", "n1"},
		"stopped and over":            {[]StateEvent{start, ready, stopped}, over, "done", "n1"},
		"stopped and no answer":       {[]StateEvent{start, ready, stopped}, silent, "running", "n1"},
		"stopped with no scheduler":   {[]StateEvent{start, ready, stopped}, nil, "done", "n1"},
		"ended by itself":             {[]StateEvent{start, {Type: "done", ExitCode: &failed}}, pending, "failed", "n1"},
		"started again after a stop":  {[]StateEvent{start, ready, stopped, again}, running, "starting", "n2"},
		"node lost and started again": {[]StateEvent{start, ready, again}, running, "starting", "n2"},
		"time is up and queued again": {[]StateEvent{long}, pending, "pending", ""},
		"time is up and over":         {[]StateEvent{long}, over, "done", "n1"},
	} {
		scheduler.SetActiveScheduler(tc.sched)
		id := strings.ReplaceAll(name, " ", "-")
		if err := os.MkdirAll(config.GetHelperStateDir(id), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := AppendHistory(&HelperRun{ID: id, Name: id, JobID: "7", Runner: "SLURM", Status: "pending", StartedAt: at(3 * time.Hour), WalltimeSecs: 3600}); err != nil {
			t.Fatal(err)
		}
		for _, ev := range tc.events {
			if err := AppendEvent(id, ev); err != nil {
				t.Fatal(err)
			}
		}
		for range 2 { // a second look says the same
			if _, err := RunningHelpers(id); err != nil {
				t.Fatal(err)
			}
			if r := HistoryEntryForID(id); r.Status != tc.status || r.Node != tc.node {
				t.Errorf("%s: %s on %q, want %s on %q", name, r.Status, r.Node, tc.status, tc.node)
			}
		}
	}

	// The job of a waiting run starts, and so does one that was closed.
	scheduler.SetActiveScheduler(running)
	now := time.Now()
	for _, id := range []string{"stopped-and-queued-again", "stopped-with-no-scheduler"} {
		if err := AppendEvent(id, StateEvent{Type: "start", Node: "n3", Ts: now}); err != nil {
			t.Fatal(err)
		}
		runs, _ := RunningHelpers(id)
		if len(runs) != 1 || runs[0].Status != "starting" || runs[0].Node != "n3" || runs[0].Port != 0 || !runs[0].StartedAt.Equal(now) || runs[0].EndedAt != nil {
			t.Errorf("%s: after its new start %+v", id, runs)
		}
	}
}
