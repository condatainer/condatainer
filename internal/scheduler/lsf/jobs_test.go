package lsf

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/scheduler/schedulertest"
)

// recordedLsf is a client whose bjobs prints what LSF 10.1.0.15 printed for a set of jobs.
func recordedLsf(t *testing.T, after string) (*lsfClient, string) {
	t.Helper()
	dir, calls := schedulertest.Tools(t, map[string]string{
		"bsub": "", "bparams": "", "bjobs": "cat '" + schedulertest.Fixture(t, "bjobs.txt", "lsfuser") + "'\n" + after,
	})
	return newLsfClient(filepath.Join(dir, "bsub")), calls
}

func TestLsfLookupReadsEveryState(t *testing.T) {
	l, calls := recordedLsf(t, "echo 'Job <99999> is not found' >&2; exit 255")
	ids := schedulertest.JobIDs(t, Kind, "1349", "1350", "1351", "1352", "1353", "1354", "1355", "1356", "1357", "1358", "1359", "1361", "99999", "88888")
	jobs, err := l.LookupJobs(t.Context(), ids)
	if err != nil {
		t.Fatal(err)
	}
	schedulertest.CheckJobs(t, jobs,
		"1349 success exit 0",
		"1350 failed nonzero_exit exit 3",
		"1351 failed nonzero_exit signal 11",
		"1352 running",
		"1353 held (Job was suspended by the user while pending)",
		"1354 pending afterok:1352 afterany:1353 (Job dependency condition not satisfied)",
		"1355 cancelled afterok:1350!",
		"1356[2] running",
		"1356[3] running",
		"1356[4] pending (Job array has reached its running element limit (Limit Value: 2))",
		"1356[1] failed nonzero_exit exit 2",
		"1357 cancelled",
		"1358 cancelled",
		"1359 suspended",
		"1361 pending afterok:1350! (Dependency condition invalid or never satisfied)",
		"99999 notfound",
		"88888 unknown", // bjobs said nothing of it
	)
	// One bjobs, and one bparams for what the memory in a request counts for.
	if n := schedulertest.CountCalls(t, calls); n != 2 {
		t.Errorf("%d calls, want 2", n)
	}
}

func TestLsfJobFields(t *testing.T) {
	l, _ := recordedLsf(t, "")
	jobs, err := l.LookupJobs(t.Context(), schedulertest.JobIDs(t, Kind, "1349", "1352", "1360", "1356[2]"))
	if err != nil {
		t.Fatal(err)
	}
	ok, run, hybrid, task := jobs[0], jobs[1], jobs[2], jobs[3]
	at := func(s string) time.Time {
		when, _ := time.ParseInLocation(time.DateTime, s, time.Local)
		return when
	}
	if ok.Name != "ok|bar" || ok.TimeLimit != 10*time.Minute || ok.Elapsed != 2*time.Second || ok.PeakMemMB != 8 || ok.CpuTime == nil ||
		!ok.EndTime.Equal(at("2026-12-31 01:48:46")) || !strings.HasSuffix(ok.Stdout, "/s6/1349.out") || strings.Contains(ok.Stdout, "$") || ok.Stderr != ok.Stdout {
		t.Errorf("ended job = %+v", ok)
	}
	if !run.EndTime.IsZero() || !run.StartTime.Equal(at("2026-12-31 01:48:44")) || run.Cpus != 3 || !reflect.DeepEqual(run.NodeList, []string{"node2", "head"}) {
		t.Errorf("a running job has no end yet: %+v", run)
	}
	if hybrid.Cpus != 8 || hybrid.NodeCount != 2 || hybrid.Ranks != 4 || hybrid.CpusPerRank != 2 || hybrid.RanksPerNode != 2 || hybrid.MemMB != 300 {
		t.Errorf("4 ranks of 2 cores on 2 hosts = %+v", hybrid)
	}
	if task.Name != "arr" || task.ArrayIndex != "2" {
		t.Errorf("task = %+v", task)
	}
}

// The memory of a job that waits is known once its hosts or its slots are.
func TestLsfWaitingMemory(t *testing.T) {
	for _, c := range []struct {
		perTask, request string
		want             int64
	}{
		{"", "rusage[mem=150.00] span[ptile=2]", 300},
		{"", "rusage[mem=150.00] span[hosts=1]", 150},
		{"", "rusage[mem=150.00]", 0},
		{"echo 'RESOURCE_RESERVE_PER_TASK = Y'", "rusage[mem=150.00]", 600},
	} {
		dir, _ := schedulertest.Tools(t, map[string]string{"bsub": "", "bparams": c.perTask})
		j := newLsfClient(filepath.Join(dir, "bsub")).jobFromRow(lsfRow{"stat": "PEND", "min_req_proc": "4", "combined_resreq": c.request}, time.Now())
		if j.MemMB != c.want {
			t.Errorf("%q with bparams %q = %d MB, want %d", c.request, c.perTask, j.MemMB, c.want)
		}
	}
}

func TestLsfMemoryInTheUnitOfTheSite(t *testing.T) {
	t.Setenv("LSF_UNIT_FOR_LIMITS", "GB")
	for request, want := range map[string]int64{"rusage[mem=1.50]": 1536, "rusage[mem=0.20]": 205, "rusage[mem=2.00]": 2048} {
		if j := (&lsfClient{}).jobFromRow(lsfRow{"stat": "PEND", "slots": "1", "combined_resreq": request}, time.Now()); j.MemMB != want {
			t.Errorf("%q = %d MB, want %d", request, j.MemMB, want)
		}
	}
}

func TestParseLsfDuration(t *testing.T) {
	for _, c := range []struct {
		text string
		unit time.Duration
		want time.Duration
	}{
		{"10.0", time.Minute, 10 * time.Minute},
		{"10.0/node1", time.Minute, 10 * time.Minute},
		{"01:30:00", time.Minute, 90 * time.Minute},
		{"00:00:03", time.Second, 3 * time.Second},
		{"8 second(s)", time.Second, 8 * time.Second},
		{"", time.Second, 0},
		{"1:x:00", time.Second, 0},
	} {
		if got := parseLsfDuration(c.text, c.unit); got != c.want {
			t.Errorf("%q = %v, want %v", c.text, got, c.want)
		}
	}
}

func TestLsfLimitOfANewJobIsLeftOutUntilLsfReadIt(t *testing.T) {
	row := lsfRow{"stat": "PEND", "runtimelimit": "150.0", "pend_reason": "New job is waiting for scheduling;"}
	if j := (&lsfClient{}).jobFromRow(row, time.Now()); j.TimeLimit != 0 {
		t.Errorf("limit = %v before LSF read the request", j.TimeLimit)
	}
	row["runtimelimit"], row["combined_resreq"] = "10.0", "select[type == local]"
	if j := (&lsfClient{}).jobFromRow(row, time.Now()); j.TimeLimit != 10*time.Minute {
		t.Errorf("limit = %v, want 10m", j.TimeLimit)
	}
}

func TestLsfStates(t *testing.T) {
	const rows = `printf '7\03717\037%s\037%s\n'`
	for name, tc := range map[string]struct {
		body    string
		want    model.JobState
		wantErr bool
	}{
		"forgotten, exit 0":       {"echo 'Job <7> is not found' >&2", model.JobNotFound, false},
		"forgotten, exit 255":     {"echo 'Job <7> is not found' >&2; exit 255", model.JobNotFound, false},
		"another job's not found": {"echo 'Job <77> is not found' >&2; exit 255", model.JobUnknown, false},
		"LSF is down":             {"echo 'LSF is down. Please wait ...' >&2; exit 255", model.JobUnknown, true},
		"an array has its tasks":  {rows + " DONE - ; " + rows + " RUN -", model.JobRunning, false},
		"a field it does not know": {`case "$*" in *exit_reason*) echo '<exit_reason> in the format string is not a valid field name.' >&2; exit 255;; esac
printf '7\0370\037EXIT\n'`, model.JobFailed, false},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := model.StateOf(t.Context(), &lsfClient{bjobsBin: schedulertest.FakeTool(t, tc.body)}, "7")
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("state = %s, %v, want %s, error %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

// bjobs says EXIT for a job between two runs and for a cancelled one. Only the reason tells them from a failure.
func TestLsfJobState(t *testing.T) {
	for _, c := range []struct {
		stat, reason string
		want         model.JobState
	}{
		{"PEND", "", model.JobPending}, {"PSUSP", "", model.JobHeld}, {"RUN", "", model.JobRunning}, {"UNKWN", "", model.JobRunning}, {"ZOMBI", "", model.JobRunning},
		{"USUSP", "", model.JobSuspended}, {"SSUSP", "", model.JobSuspended}, {"DONE", "", model.JobSuccess}, {"EXIT", "", model.JobFailed}, {"OTHER", "", model.JobUnknown},
		{"EXIT", "TERM_REQUEUE_OWNER: job killed and requeued by owner", model.JobPending},
		{"EXIT", "TERM_OWNER: job killed by owner", model.JobCancelled},
		{"EXIT", "TERM_ADMIN: job killed by root or an administrator", model.JobCancelled},
		{"EXIT", "TERM_RUNLIMIT: job killed after reaching LSF run time limit", model.JobFailed},
	} {
		if got := lsfJobState(c.stat, c.reason); got != c.want {
			t.Errorf("%s %q = %v, want %v", c.stat, c.reason, got, c.want)
		}
	}
}

// A job that LSF ended has no exit code, since the code is LSF's kill.
func TestLsfLimitIsTheFailure(t *testing.T) {
	for reason, want := range map[string]string{
		"TERM_RUNLIMIT: job killed after reaching LSF run time limit": "7 failed timeout",
		"TERM_MEMLIMIT: job killed after reaching LSF memory usage":   "7 failed out_of_memory",
		"TERM_PREEMPT: job killed after preemption":                   "7 failed (TERM_PREEMPT: job killed after preemption)",
	} {
		j := (&lsfClient{}).jobFromRow(lsfRow{"jobid": "7", "stat": "EXIT", "exit_code": "140", "exit_reason": reason}, time.Now())
		if got := schedulertest.JobLine(j); got != want {
			t.Errorf("%s = %q, want %q", reason, got, want)
		}
	}
}

// An LSF that prints no year means the last such day.
func TestParseLsfTime(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"Dec 31 01:36:46 2026":   time.Date(2026, 12, 31, 1, 36, 46, 0, time.UTC),
		"Dec 31 02:06:47 2026 L": time.Date(2026, 12, 31, 2, 6, 47, 0, time.UTC),
		"Dec 31 01:36":           time.Date(2026, 12, 31, 1, 36, 0, 0, time.UTC),
		"Jan  2 11:00 L":         time.Date(2027, 1, 2, 11, 0, 0, 0, time.UTC),
		"":                       {},
	} {
		if got := parseLsfTime(in, now); !got.Equal(want) {
			t.Errorf("%q = %v, want %v", in, got, want)
		}
	}
}

func TestLsfCancelReadsALineForEachJob(t *testing.T) {
	dir, calls := schedulertest.Tools(t, map[string]string{"bsub": "", "bkill": `cat <<'END'
Job <1> is being terminated
Job <2>: Job has already finished
Job <3[4]>: Operation is in progress
END
exit 255`})
	results, err := newLsfClient(filepath.Join(dir, "bsub")).Cancel(t.Context(), schedulertest.JobIDs(t, Kind, "1", "2", "3[4]", "5"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range results {
		got = append(got, r.ID.String()+" "+string(r.Outcome)+" "+r.Message)
	}
	want := []string{"1 sent ", "2 error Job has already finished", "3[4] sent ", "5 error bkill said nothing about it"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if n := schedulertest.CountCalls(t, calls); n != 1 {
		t.Errorf("%d calls, want 1", n)
	}
}
