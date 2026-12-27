package helper

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/settings"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
)

// addHistoryRun records a run with a state folder, started n seconds after the epoch.
func addHistoryRun(t *testing.T, id, status string, n int) {
	t.Helper()
	if err := os.MkdirAll(config.GetHelperStateDir(id), 0o755); err != nil {
		t.Fatal(err)
	}
	run := &HelperRun{ID: id, Name: "svc", Status: status, StartedAt: time.Unix(int64(n), 0)}
	if err := AppendHistory(run); err != nil {
		t.Fatal(err)
	}
}

// kept reports whether a run's history entry and state folder both exist.
func kept(t *testing.T, id string) bool {
	t.Helper()
	_, err := os.Stat(config.GetHelperStateDir(id))
	entry := HistoryEntryForID(id) != nil
	if (err == nil) != entry {
		t.Errorf("%s: state folder exists = %v, history entry exists = %v", id, err == nil, entry)
	}
	return entry
}

func TestPruneHistoryRemovesTheStateOfTheEntriesItDrops(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	addHistoryRun(t, "active", "running", 0)
	for i := 1; i <= 4; i++ {
		addHistoryRun(t, "done"+strconv.Itoa(i), "done", i)
	}

	if err := pruneHistory(2); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"active": true, "done1": false, "done2": false, "done3": true, "done4": true} {
		if got := kept(t, id); got != want {
			t.Errorf("%s kept = %v, want %v", id, got, want)
		}
	}
}

// Finishing a run prunes history to helper.history_limit finished entries. A run still going is never counted or dropped.
func TestFinishingARunPrunesToTheHistoryLimit(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	settingstest.Override(t, "helper.history_limit", "1")
	addHistoryRun(t, "old1", "done", 1)
	addHistoryRun(t, "old2", "done", 2)
	for i, id := range []string{"run1", "run2", "run3"} {
		addHistoryRun(t, id, "running", 3+i)
	}

	if err := UpdateHistoryStatus("run1", "done", time.Unix(10, 0)); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"old1": false, "old2": false, "run1": true, "run2": true, "run3": true} {
		if got := kept(t, id); got != want {
			t.Errorf("%s kept = %v, want %v", id, got, want)
		}
	}
}

// A run that started early and ends last is the newest finished run, so it is kept even after another run's prune moved it in the file.
func TestPruneKeepsARunThatEndedLastEvenIfItStartedFirst(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	settingstest.Override(t, "helper.history_limit", "2")
	addHistoryRun(t, "long", "running", 0)
	addHistoryRun(t, "a", "done", 1)
	addHistoryRun(t, "b", "running", 2)

	if err := UpdateHistoryStatus("b", "done", time.Unix(20, 0)); err != nil {
		t.Fatal(err)
	}
	if err := UpdateHistoryStatus("long", "done", time.Unix(30, 0)); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"a": false, "b": true, "long": true} {
		if got := kept(t, id); got != want {
			t.Errorf("%s kept = %v, want %v", id, got, want)
		}
	}
	runs, err := LoadHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[0].ID != "long" || runs[1].ID != "b" {
		t.Errorf("history order = %v, want [long b]", runs)
	}
}

// A limit of 0 keeps every finished entry.
func TestHistoryLimitZeroKeepsEverything(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	settingstest.Override(t, "helper.history_limit", "0")
	for i := 1; i <= 5; i++ {
		addHistoryRun(t, "done"+strconv.Itoa(i), "done", i)
	}
	addHistoryRun(t, "run", "running", 6)

	if err := UpdateHistoryStatus("run", "done", time.Unix(10, 0)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"done1", "done2", "done3", "done4", "done5", "run"} {
		if !kept(t, id) {
			t.Errorf("%s was pruned with a limit of 0", id)
		}
	}
}

func TestHistoryLimitRefusesANegativeValue(t *testing.T) {
	if restore, err := settings.OverrideValue("helper.history_limit", "-1"); err == nil {
		restore()
		t.Error("a negative helper.history_limit was accepted")
	}
}

// The history holds the parameters a run was given, so it is only its owner's: created 0600, and left 0600 by a rewrite.
func TestHistoryIsPrivate(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	mode := func() os.FileMode {
		t.Helper()
		info, err := os.Stat(HistoryPath())
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}
	addHistoryRun(t, "a", "running", 0)
	if got := mode(); got != 0o600 {
		t.Errorf("created %o, want 600", got)
	}
	// A history written before is tightened by its next rewrite.
	if err := os.Chmod(HistoryPath(), 0o664); err != nil {
		t.Fatal(err)
	}
	if err := UpdateHistoryRun("a", func(r *HelperRun) { r.Status = "done" }); err != nil {
		t.Fatal(err)
	}
	if got := mode(); got != 0o600 {
		t.Errorf("rewritten %o, want 600", got)
	}
}

// The temp folder of a finished run is removed, also of one that failed. An active run and a folder of no run keep theirs.
func TestPruneStaleTmpdirsRemovesThoseOfFinishedRuns(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("CNT_TMPDIR", t.TempDir())
	left := map[string]bool{"done": false, "failed": false, "running": true, "unknown": true}
	for id := range left {
		if id != "unknown" {
			addHistoryRun(t, id, id, 1)
		}
		if err := os.MkdirAll(filepath.Join(config.GetTmpDir(), id), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	pruneStaleTmpdirs()
	for id, want := range left {
		if _, err := os.Stat(filepath.Join(config.GetTmpDir(), id)); (err == nil) != want {
			t.Errorf("%s left = %v, want %v", id, err == nil, want)
		}
	}
}
