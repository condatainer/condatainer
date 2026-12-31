package server

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// A job may queue longer than its walltime. The watcher keeps it while it queues and after it starts.
func TestWatcherKeepsAJobThatQueuedLongerThanItsWalltime(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	const id = "igv-1"
	if err := os.MkdirAll(config.GetHelperStateDir(id), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := helper.AppendHistory(&helper.HelperRun{ID: id, Name: "igv", JobID: "7", Runner: "SLURM", Status: "pending",
		StartedAt: time.Now().Add(-3 * time.Hour), WalltimeSecs: 3600}); err != nil {
		t.Fatal(err)
	}
	w := newWatcher(&srv{ctx: context.Background(), proxies: newProxyRegistry(nil)})
	check := func(when, want string) {
		t.Helper()
		w.pollHelper(id)
		if got := helper.HistoryEntryForID(id).Status; got != want {
			t.Fatalf("%s: status = %q, want %q", when, got, want)
		}
	}

	check("queued", "pending")
	w.schedResults <- schedResult{id: id, state: model.JobHeld}
	w.applySchedResults()
	check("the scheduler holds it", "pending")
	w.schedResults <- schedResult{id: id, state: model.JobSuspended}
	w.applySchedResults()
	check("the scheduler started it", "starting")
	if err := helper.AppendEvent(id, helper.StateEvent{Type: "start", Node: "n1"}); err != nil {
		t.Fatal(err)
	}
	check("started", "starting")
	inf := w.info[id]
	inf.startedAt = time.Now().Add(-2 * time.Hour)
	w.info[id] = inf
	check("past its walltime", "done")
}
