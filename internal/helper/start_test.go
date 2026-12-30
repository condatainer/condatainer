package helper

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

func TestPollOnceStart(t *testing.T) {
	t.Setenv("CNT_HELPER_ID", "demo-1")
	t.Setenv("CNT_HELPER_STATE_DIR", t.TempDir())
	if err := AppendEvent("demo-1", StateEvent{Type: "start", Node: "node07.cluster.edu", JobID: "42"}); err != nil {
		t.Fatal(err)
	}

	got := PollOnce("demo-1", 0)
	if got.Start == nil || got.Start.Node != "node07.cluster.edu" || got.Start.JobID != "42" {
		t.Fatalf("Start = %+v; want node07.cluster.edu, job 42", got.Start)
	}
	if got.Ready != nil || got.Done != nil {
		t.Errorf("Ready = %+v, Done = %+v; want neither", got.Ready, got.Done)
	}
}

// A start moves a pending run to starting and records the node. A later ready keeps that node and the time, which the walltime counts from.
func TestStartThenReadyKeepsNodeAndTime(t *testing.T) {
	run := HelperRun{Status: "pending", StartedAt: time.Unix(10, 0)}
	run.ApplyStart(&StartState{Node: "node07.cluster.edu", Timestamp: time.Unix(50, 0)})
	if !run.StartedAt.Equal(time.Unix(50, 0)) {
		t.Errorf("started at %v; want the time of the start event", run.StartedAt)
	}
	if run.Status != "starting" || run.Node != "node07.cluster.edu" {
		t.Fatalf("after start: status %q, node %q", run.Status, run.Node)
	}

	run.ApplyReady(&ReadyState{Node: "node07", Port: 8080, WalltimeSec: 3600, Timestamp: time.Unix(100, 0)})
	if run.Status != "running" || run.Node != "node07.cluster.edu" {
		t.Errorf("after ready: status %q, node %q; want running, node07.cluster.edu", run.Status, run.Node)
	}
	if !run.EstimatedEnd().Equal(time.Unix(50, 0).Add(time.Hour)) {
		t.Errorf("ends at %v; want 1h after the start event", run.EstimatedEnd())
	}
	if run.Port != 8080 || run.Walltime() != time.Hour {
		t.Errorf("port %d, walltime %v; want 8080, 1h", run.Port, run.Walltime())
	}
}

func TestReadyWithoutStartSetsNode(t *testing.T) {
	run := HelperRun{Status: "pending"}
	run.ApplyReady(&ReadyState{Node: "node07"})
	if run.Node != "node07" {
		t.Errorf("node %q; want node07", run.Node)
	}
}

// A start that arrives after the run moved on does not reopen its status.
func TestApplyStartKeepsLaterStatus(t *testing.T) {
	run := HelperRun{Status: "running", Node: "a.b"}
	run.ApplyStart(&StartState{Node: "a.b"})
	if run.Status != "running" {
		t.Errorf("status %q; want running", run.Status)
	}
}

// A ready event read after the run was stopped does not make it active again.
func TestReadyAfterTheEndKeepsTheRunEnded(t *testing.T) {
	ended := time.Unix(90, 0)
	run := HelperRun{Status: "done", StartedAt: time.Unix(50, 0), EndedAt: &ended}
	want := run
	run.ApplyReady(&ReadyState{Node: "node07", Port: 8080, WalltimeSec: 3600, Timestamp: time.Unix(100, 0)})
	if !reflect.DeepEqual(run, want) {
		t.Errorf("run = %+v; want it unchanged", run)
	}
}

func TestShortNode(t *testing.T) {
	for in, want := range map[string]string{
		"node07.cluster.edu": "node07",
		"node07":             "node07",
		"10.0.0.5":           "10.0.0.5",
		"":                   "",
	} {
		if got := ShortNode(in); got != want {
			t.Errorf("ShortNode(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestHistoryRecordStoresWalltimeInSeconds(t *testing.T) {
	data, err := json.Marshal(HelperRun{ID: "x", WalltimeSecs: 43200})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"walltime_secs":43200`) {
		t.Errorf("record = %s; want walltime_secs in seconds", data)
	}
	if got := (&HelperRun{WalltimeSecs: 43200}).Walltime(); got != 12*time.Hour {
		t.Errorf("Walltime() = %v, want 12h", got)
	}
}

// A job may queue longer than its walltime, which counts only from its start.
func TestAQueuedRunOutlivesItsWalltime(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Cleanup(func() { scheduler.SetActiveScheduler(nil) })
	add := func(id string) {
		t.Helper()
		if err := os.MkdirAll(config.GetHelperStateDir(id), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := AppendHistory(&HelperRun{ID: id, Name: id, JobID: "7", Runner: "SLURM", Status: "pending",
			StartedAt: time.Now().Add(-3 * time.Hour), WalltimeSecs: 3600}); err != nil {
			t.Fatal(err)
		}
	}
	started := func(id string, ago time.Duration) {
		t.Helper()
		if err := AppendEvent(id, StateEvent{Type: "start", Node: "n1", Ts: time.Now().Add(-ago)}); err != nil {
			t.Fatal(err)
		}
	}
	alive := func(id string) bool {
		t.Helper()
		runs, err := RunningHelpers(id)
		if err != nil {
			t.Fatal(err)
		}
		return len(runs) == 1
	}

	scheduler.SetActiveScheduler(cancelScheduler{state: model.JobPending})
	add("queued")
	if !alive("queued") {
		t.Error("a job still in the queue was closed")
	}
	started("queued", time.Minute)
	if !alive("queued") {
		t.Error("a job that started a minute ago was closed")
	}
	add("expired")
	started("expired", 2*time.Hour)
	if alive("expired") {
		t.Error("a job past its walltime is still listed")
	}
	scheduler.SetActiveScheduler(cancelScheduler{state: model.JobNotFound})
	add("cancelled")
	if alive("cancelled") {
		t.Error("a queued job the scheduler no longer has is still listed")
	}
}

// A usage event is read back, is ignored by the poll, and is copied into the run's record when it ends.
func TestUsageEventReachesTheHistoryRecord(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	addHistoryRun(t, "svc-1", "running", 1)
	t.Setenv("CNT_HELPER_ID", "svc-1")
	t.Setenv("CNT_HELPER_STATE_DIR", config.GetHelperStateDir("svc-1"))

	used := &UsageStats{WallSecs: 3441, CPUSecs: 15709, PeakMemMB: 31950}
	if err := AppendEvent("svc-1", StateEvent{Type: "usage", Usage: used}); err != nil {
		t.Fatal(err)
	}
	if got := PollOnce("svc-1", 0); got.Start != nil || got.Ready != nil || got.Done != nil || len(got.NewMessages) != 0 {
		t.Errorf("a usage event changed the poll: %+v", got)
	}
	if got, _ := ReadUsageEvent("svc-1"); got == nil || *got != *used {
		t.Fatalf("ReadUsageEvent = %+v, want %+v", got, used)
	}

	if err := UpdateHistoryStatus("svc-1", "done", time.Unix(10, 0)); err != nil {
		t.Fatal(err)
	}
	run := HistoryEntryForID("svc-1")
	if run == nil || run.Usage == nil || *run.Usage != *used {
		t.Fatalf("history usage = %+v, want %+v", run, used)
	}
	data, _ := json.Marshal(run)
	if !strings.Contains(string(data), `"usage":{"wall_secs":3441,"cpu_secs":15709,"peak_mem_mb":31950}`) ||
		!strings.Contains(string(data), `"walltime_secs":0`) {
		t.Errorf("record = %s", data)
	}
}

// A run that wrote no usage event has no usage in its record.
func TestRunWithoutUsageEventHasNone(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	addHistoryRun(t, "svc-2", "running", 1)
	if err := UpdateHistoryStatus("svc-2", "done", time.Unix(10, 0)); err != nil {
		t.Fatal(err)
	}
	if run := HistoryEntryForID("svc-2"); run == nil || run.Usage != nil {
		t.Errorf("history entry = %+v, want no usage", run)
	}
	data, _ := json.Marshal(HelperRun{ID: "x"})
	if strings.Contains(string(data), "usage") {
		t.Errorf("record = %s; a run that never measured carries no usage", data)
	}
}
