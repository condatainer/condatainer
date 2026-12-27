package server

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/scheduler"
)

// addActiveRun records an active run of a scheduler job, with the events it wrote.
func addActiveRun(t *testing.T, id, status string, events ...helper.StateEvent) {
	t.Helper()
	if err := os.MkdirAll(config.GetHelperStateDir(id), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := helper.AppendHistory(&helper.HelperRun{ID: id, Name: "igv", JobID: "7", Runner: "SLURM", Status: status,
		StartedAt: time.Now().Add(-3 * time.Hour), WalltimeSecs: 3600}); err != nil {
		t.Fatal(err)
	}
	for _, ev := range events {
		if err := helper.AppendEvent(id, ev); err != nil {
			t.Fatal(err)
		}
	}
}

// What a helper wrote while no server ran is recorded when one starts.
func TestWatcherAppliesWhatHappenedWhileItWasDown(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	failed, ended := 1, time.Now().Add(-2*time.Hour)
	addActiveRun(t, "igv-ready", "pending",
		helper.StateEvent{Type: "start", Node: "n1.site", Ts: time.Now().Add(-time.Minute)},
		helper.StateEvent{Type: "ready", Node: "n1", Port: 9000, WalltimeSec: 3600})
	addActiveRun(t, "igv-failed", "running", helper.StateEvent{Type: "done", ExitCode: &failed, Ts: ended})

	w := newWatcher(&srv{ctx: context.Background(), proxies: newProxyRegistry(nil)})
	w.prePopulateDone()
	w.reconcileOnStart(context.Background())

	if r := helper.HistoryEntryForID("igv-ready"); r.Status != "running" || r.Port != 9000 || r.Node != "n1.site" {
		t.Errorf("ready while down: status %q, port %d, node %q; want running, 9000, n1.site", r.Status, r.Port, r.Node)
	}
	if inf := w.info["igv-ready"]; inf.status != "running" || inf.node != "n1" || inf.port != 9000 {
		t.Errorf("ready while down: the watcher holds %+v", inf)
	}
	if r := helper.HistoryEntryForID("igv-failed"); r.Status != "failed" || r.EndedAt == nil || !r.EndedAt.Equal(ended) {
		t.Errorf("failed while down: status %q, ended %v; want failed at %v", r.Status, r.EndedAt, ended)
	}
}

// The scheduler may say a job is gone before its done event is polled. The event still decides how it ended.
func TestOwnDoneEventDecidesOverTheScheduler(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	addActiveRun(t, "igv-1", "pending")
	w := newWatcher(&srv{ctx: context.Background(), proxies: newProxyRegistry(nil)})
	w.prePopulateDone()
	failed := 1
	if err := helper.AppendEvent("igv-1", helper.StateEvent{Type: "done", ExitCode: &failed}); err != nil {
		t.Fatal(err)
	}
	w.applySchedResult(schedResult{id: "igv-1", status: scheduler.JobStatusDone})
	if got := helper.HistoryEntryForID("igv-1").Status; got != "failed" {
		t.Errorf("status = %q, want failed", got)
	}
}

// A job that is gone with no done event failed, unless it never started, its time was up or it was stopped.
func TestAJobGoneWithNoDoneEventFailedWhenItWasKilled(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	add := func(id, status string, ago time.Duration) {
		t.Helper()
		if err := os.MkdirAll(config.GetHelperStateDir(id), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := helper.AppendHistory(&helper.HelperRun{ID: id, Name: "igv", JobID: "7", Runner: "SLURM", Status: status,
			StartedAt: time.Now().Add(-ago), WalltimeSecs: 3600}); err != nil {
			t.Fatal(err)
		}
	}
	add("killed", "running", 10*time.Minute)
	add("cancelled-in-queue", "pending", 10*time.Minute)
	add("out-of-time", "running", 61*time.Minute)
	add("stopped", "running", 10*time.Minute)
	w := newWatcher(&srv{ctx: context.Background(), proxies: newProxyRegistry(nil)})
	w.prePopulateDone()
	stoppedAt := time.Now().Add(-time.Minute)
	if err := helper.UpdateHistoryStatus("stopped", "done", stoppedAt); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"killed": "failed", "cancelled-in-queue": "done", "out-of-time": "done", "stopped": "done"} {
		w.applySchedResult(schedResult{id: id, status: scheduler.JobStatusDone})
		if got := helper.HistoryEntryForID(id).Status; got != want {
			t.Errorf("%s: status = %q, want %q", id, got, want)
		}
		if _, held := w.info[id]; held {
			t.Errorf("%s is still watched", id)
		}
	}
	if r := helper.HistoryEntryForID("stopped"); !r.EndedAt.Equal(stoppedAt) {
		t.Errorf("stopped: ended %v, want %v", r.EndedAt, stoppedAt)
	}
}
