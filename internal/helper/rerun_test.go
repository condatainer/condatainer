package helper

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestApplyHistoryRunRestoresSlotsTheScriptStillDeclares(t *testing.T) {
	script := filepath.Join(t.TempDir(), "igv")
	text := "#!/bin/bash\n#SLOT: genome default=a/genome/1 choices=a/genome/1,a/genome/49 desc=genome\n#SLOT: ann optional=true desc=annotation\n"
	if err := os.WriteFile(script, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	opts := RunOptions{ScriptPath: script}
	ApplyHistoryRun(&opts, &HelperRun{Slots: map[string]string{
		"genome": "a/genome/49", "ann": "a/ann/1", "gone": "x/y/1",
	}})
	if want := []string{"genome=a/genome/49", "ann=a/ann/1"}; !slices.Equal(opts.Slots, want) {
		t.Errorf("Slots = %v, want %v", opts.Slots, want)
	}
}

func TestApplyHistoryRunRestoresAccountAndPartition(t *testing.T) {
	opts := RunOptions{Account: "typed", Partition: "typed"}
	ApplyHistoryRun(&opts, &HelperRun{Account: "lab", Partition: "gpu"})
	if opts.Account != "lab" || opts.Partition != "gpu" {
		t.Errorf("Account/Partition = %q/%q, want lab/gpu", opts.Account, opts.Partition)
	}
	ApplyHistoryRun(&opts, &HelperRun{})
	if opts.Account != "lab" || opts.Partition != "gpu" {
		t.Errorf("a record with none changed them to %q/%q", opts.Account, opts.Partition)
	}
}

func TestApplyHistoryRunRestoresNoProject(t *testing.T) {
	var opts RunOptions
	ApplyHistoryRun(&opts, &HelperRun{})
	if opts.NoProject {
		t.Error("a record without it set NoProject")
	}
	ApplyHistoryRun(&opts, &HelperRun{NoProject: true})
	if !opts.NoProject {
		t.Error("a record with it did not set NoProject")
	}
}

// addRun records a run of a helper that ended n seconds after the epoch.
func addRun(t *testing.T, id, name, status string, n int) {
	t.Helper()
	ended := time.Unix(int64(n), 0)
	run := &HelperRun{ID: id, Name: name, Status: status, StartedAt: ended.Add(-time.Minute), EndedAt: &ended}
	if err := AppendHistory(run); err != nil {
		t.Fatal(err)
	}
}

func finishedIDs(name string) []string {
	var ids []string
	for _, r := range FinishedRuns(name) {
		ids = append(ids, r.ID)
	}
	return ids
}

// Two runs in one directory are two runs, and a run counts once however many records it has.
func TestFinishedRunsCountsEachRunOnceNewestFirst(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	addRun(t, "svc-a", "svc", "done", 10)
	addRun(t, "svc-b", "svc", "failed", 30)
	addRun(t, "svc-c", "svc", "done", 20)
	addRun(t, "svc-live", "svc", "running", 40)
	addRun(t, "other-a", "other", "done", 50)
	addRun(t, "svc-a", "svc", "done", 10) // a second record of the same run
	if want := []string{"svc-b", "svc-c", "svc-a"}; !slices.Equal(finishedIDs("svc"), want) {
		t.Errorf("FinishedRuns = %v, want %v", finishedIDs("svc"), want)
	}
}

func TestFindRerun(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	addRun(t, "svc-a", "svc", "done", 10)
	addRun(t, "svc-b", "svc", "failed", 30)
	addRun(t, "svc-live", "svc", "running", 40)
	addRun(t, "other-a", "other", "done", 50)

	for ref, want := range map[string]string{"1": "svc-b", "2": "svc-a", "svc-a": "svc-a", "svc-live": "svc-live"} {
		r, err := FindRerun("svc", ref)
		if err != nil || r.ID != want {
			t.Errorf("FindRerun(%q) = %v, %v; want %s", ref, r, err, want)
		}
	}
	for _, ref := range []string{"0", "3", "12", "other-a", "nope"} {
		if _, err := FindRerun("svc", ref); err == nil || err.Error() != "run "+ref+" of svc missing" {
			t.Errorf("FindRerun(%q) error = %v, want run %s of svc missing", ref, err, ref)
		}
	}
}
