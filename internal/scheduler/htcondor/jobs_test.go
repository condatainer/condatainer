package htcondor

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/scheduler/schedulertest"
)

// recordedHTCondor is a client whose condor_q and condor_history print what HTCondor 26.0.3 printed.
func recordedHTCondor(t *testing.T) (*htcondorClient, string) {
	t.Helper()
	noGap(t)
	dir, calls := schedulertest.Tools(t, map[string]string{
		"condor_submit":  "",
		"condor_q":       "cat '" + schedulertest.Fixture(t, "condor_q.json", "submituser") + "'",
		"condor_history": "cat '" + schedulertest.Fixture(t, "condor_history.json", "submituser") + "'",
	})
	return newHTCondorClient(filepath.Join(dir, "condor_submit")), calls
}

func noGap(t *testing.T) {
	old := historyGap
	historyGap = 0
	t.Cleanup(func() { historyGap = old })
}

func TestHTCondorLookupReadsEveryState(t *testing.T) {
	h, calls := recordedHTCondor(t)
	jobs, err := h.LookupJobs(t.Context(), schedulertest.JobIDs(t, Kind, "196", "197", "198", "199.0", "200", "201", "202", "203", "204", "205", "99999"))
	if err != nil {
		t.Fatal(err)
	}
	schedulertest.CheckJobs(t, jobs,
		"196 success exit 0",
		"197 failed nonzero_exit exit 3",
		"198 failed nonzero_exit signal 11",
		"199 running",
		"200 held (submitted on hold at user's request)",
		"201.2 running",
		"201.4 pending", // not made yet, so no tool lists it
		"201.3 running",
		"201.1 failed nonzero_exit exit 2",
		"201.0 success exit 0",
		"202 failed (Error from slot1_7@46108d73270d: Failed to execute '/home/"+userOf(jobs[0])+"/s6/nofile.sh' with arguments sleep 2: invalid interpreter (/bin/nonexist) specified on first line of script (errno=2: 'No such file or directory'))",
		"203 cancelled",
		"204 pending",
		"205 failed (The job attribute PeriodicRemove expression '(JobStatus == 2) && (time() - JobCurrentStartDate > 3)' evaluated to TRUE)",
		"99999 notfound",
	)
	// One condor_q, one condor_history, and the second look for the ID that neither has.
	if n := schedulertest.CountCalls(t, calls); n != 3 {
		t.Errorf("%d calls, want 3", n)
	}
}

// userOf is the user in the path of a job's log.
func userOf(j model.JobInfo) string { return strings.Split(j.Stdout, "/")[2] }

func TestHTCondorJobFields(t *testing.T) {
	h, calls := recordedHTCondor(t)
	jobs, err := h.LookupJobs(t.Context(), schedulertest.JobIDs(t, Kind, "199", "200", "204"))
	if err != nil {
		t.Fatal(err)
	}
	run, held, big := jobs[0], jobs[1], jobs[2]
	if run.Name != "run" || run.Elapsed != 23*time.Second || run.TimeLimit != 30*time.Minute || run.MemMB != 128 ||
		!reflect.DeepEqual(run.NodeList, []string{"46108d73270d"}) || !strings.HasSuffix(run.Stdout, "/s6/run.199.0.out") || run.Alias.String() != "199.0" {
		t.Errorf("running job = %+v", run)
	}
	if held.MemMB != 50 || !held.StartTime.IsZero() || big.Cpus != 500 {
		t.Errorf("jobs that wait have their request: %+v, %+v", held, big)
	}
	if n := schedulertest.CountCalls(t, calls); n != 1 {
		t.Errorf("%d calls for jobs in the queue, want 1", n)
	}
}

// A listing keeps a held job that reads as failed, since it stays in the queue until it is cancelled.
func TestHTCondorListing(t *testing.T) {
	h, calls := recordedHTCondor(t)
	jobs, err := h.ListJobs(t.Context(), model.ListOptions{})
	var ids []string
	for _, j := range jobs {
		ids = append(ids, j.ID.String())
	}
	if want := []string{"199", "200", "201.2", "201.4", "201.3", "202", "204"}; err != nil || !reflect.DeepEqual(ids, want) {
		t.Errorf("listed %v, %v; want %v", ids, err, want)
	}
	if n := schedulertest.CountCalls(t, calls); n != 1 {
		t.Errorf("%d calls, want 1", n)
	}
}

// An ended job is in neither tool for about a second.
func TestHTCondorLooksAtTheHistoryTwice(t *testing.T) {
	noGap(t)
	seen := filepath.Join(t.TempDir(), "seen")
	fixture := schedulertest.Fixture(t, "condor_history.json", "submituser")
	dir, _ := schedulertest.Tools(t, map[string]string{
		"condor_submit": "", "condor_q": "",
		"condor_history": "if [ -e '" + seen + "' ]; then cat '" + fixture + "'; else touch '" + seen + "'; echo '[ ]'; fi",
	})
	h := newHTCondorClient(filepath.Join(dir, "condor_submit"))
	jobs, err := h.LookupJobs(t.Context(), schedulertest.JobIDs(t, Kind, "196"))
	if err != nil {
		t.Fatal(err)
	}
	schedulertest.CheckJobs(t, jobs, "196 success exit 0")
}

// A history that cannot be read says nothing about an ID.
func TestHTCondorHistoryFailureIsUnknown(t *testing.T) {
	noGap(t)
	dir, _ := schedulertest.Tools(t, map[string]string{"condor_submit": "", "condor_q": "", "condor_history": "echo no >&2; exit 1"})
	jobs, err := newHTCondorClient(filepath.Join(dir, "condor_submit")).LookupJobs(t.Context(), schedulertest.JobIDs(t, Kind, "196"))
	if err != nil {
		t.Fatal(err)
	}
	schedulertest.CheckJobs(t, jobs, "196 unknown")
}

func TestHTCondorJobState(t *testing.T) {
	for ads, want := range map[string]model.JobState{
		``:                                     model.JobNotFound,
		`[ ]`:                                  model.JobNotFound,
		`[{"JobStatus":1}]`:                    model.JobPending,
		`[{"JobStatus":2}]`:                    model.JobRunning,
		`[{"JobStatus":6}]`:                    model.JobRunning,
		`[{"JobStatus":7}]`:                    model.JobSuspended,
		`[{"JobStatus":3}]`:                    model.JobCancelled,
		`[{"JobStatus":4,"ExitCode":0}]`:       model.JobSuccess,
		`[{"JobStatus":4,"ExitCode":2}]`:       model.JobFailed,
		`[{"JobStatus":9}]`:                    model.JobUnknown,
		`[{"JobStatus":5,"HoldReasonCode":1}]`: model.JobHeld,
		`[{"JobStatus":5,"HoldReasonCode":6}]`: model.JobFailed, // its script could not be run
		`[{"JobStatus":4,"ExitCode":0,"TotalSubmitProcs":2},{"JobStatus":1,"ProcId":1,"TotalSubmitProcs":2}]`: model.JobPending,
	} {
		file := filepath.Join(t.TempDir(), "ads")
		if err := os.WriteFile(file, []byte(strings.ReplaceAll(ads, `{"`, `{"ClusterId":12,"`)), 0o644); err != nil {
			t.Fatal(err)
		}
		h := &htcondorClient{condorQBin: schedulertest.FakeTool(t, "cat '"+file+"'")}
		if got, err := model.StateOf(t.Context(), h, "12"); err != nil || got != want {
			t.Errorf("%s = %v, %v; want %v", ads, got, err, want)
		}
	}
}

// CondaTainer's periodic_remove ends a job for its time and for its memory with one reason.
func TestHTCondorEndedByItsRule(t *testing.T) {
	removed := jobAd{Status: adNumber{statusRemoved, true}, RemoveReason: removedByRule + " expression 'x' evaluated to TRUE", MaxRuntime: adNumber{600, true}}
	long, memory := removed, removed
	long.WallClock = adNumber{610, true}
	memory.LastHoldCode = adNumber{holdMemory, true}
	held := jobAd{Status: adNumber{statusHeld, true}, HoldCode: adNumber{holdExecutionTime, true}}
	for name, c := range map[string]struct {
		ad   jobAd
		want string
	}{"time": {long, model.FailureTimeout}, "memory": {memory, model.FailureOutOfMemory}, "held for its time": {held, model.FailureTimeout}} {
		if j := c.ad.info(); j.State != model.JobFailed || j.Failure != c.want {
			t.Errorf("%s = %s %s, want failed %s", name, j.State, j.Failure, c.want)
		}
	}
}

// One answer covers a call with several clusters, so a task that condor_rm does not find is asked for alone.
func TestHTCondorCancel(t *testing.T) {
	dir, calls := schedulertest.Tools(t, map[string]string{"condor_submit": "", "condor_rm": `case "$*" in 8.2) echo 'Job 8.2 not found'; exit 1;; esac`})
	results, err := newHTCondorClient(filepath.Join(dir, "condor_submit")).Cancel(t.Context(), schedulertest.JobIDs(t, Kind, "6", "8.1", "7", "8.2"))
	got := map[string]model.CancelOutcome{}
	for _, r := range results {
		got[r.ID.String()] = r.Outcome
	}
	want := map[string]model.CancelOutcome{"6": model.CancelSent, "7": model.CancelSent, "8.1": model.CancelSent, "8.2": model.CancelError}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, %v; want %v", got, err, want)
	}
	if n := schedulertest.CountCalls(t, calls); n != 3 {
		t.Errorf("%d calls, want 3", n)
	}
}
