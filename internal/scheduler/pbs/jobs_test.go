package pbs

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/scheduler/schedulertest"
)

// recordedPbs is a client whose qstat prints a recorded document.
func recordedPbs(t *testing.T, fixture, after string) (*pbsClient, string) {
	t.Helper()
	dir, calls := schedulertest.Tools(t, map[string]string{
		"qsub": "", "qstat": "cat '" + schedulertest.Fixture(t, fixture, "pbsuser") + "'\n" + after,
	})
	return newPbsClient(filepath.Join(dir, "qsub")), calls
}

func TestPbsLookupReadsEveryState(t *testing.T) {
	p, calls := recordedPbs(t, "openpbs23.json", "echo 'qstat: Unknown Job Id 99999.head' >&2; exit 153")
	jobs, err := p.LookupJobs(t.Context(), schedulertest.JobIDs(t, Kind,
		"0", "1.head", "2.head", "3.head", "4.head", "5.head", "6.head", "7[]", "8.head", "9.head", "10.head", "11.head", "99999", "88888"))
	if err != nil {
		t.Fatal(err)
	}
	schedulertest.CheckJobs(t, jobs,
		"0.head success exit 0",
		"1.head failed nonzero_exit exit 3",
		"2.head failed nonzero_exit exit 139 signal 11",
		"3.head running",
		"4.head held (user hold)",
		"5.head pending afterok:3.head afterany:4.head",
		"6.head cancelled afterok:1.head!",
		"7[1].head failed nonzero_exit exit 2",
		"7[2].head running",
		"7[3].head running",
		"8.head cancelled",
		"9.head cancelled",
		"10.head pending (Can Never Run: Insufficient amount of resource: ncpus (R: 500 A: 48 T: 48))",
		"11.head failed timeout",
		"99999 notfound",
		"88888 unknown", // qstat said nothing of it
	)
	if n := schedulertest.CountCalls(t, calls); n != 1 {
		t.Errorf("%d calls, want 1", n)
	}
}

// PBS Pro 19.0.0 has no obittime and leaves the index out of a task's log path.
func TestPbsProLookup(t *testing.T) {
	p, _ := recordedPbs(t, "pbspro19.json", "")
	jobs, err := p.LookupJobs(t.Context(), schedulertest.JobIDs(t, Kind, "6", "8", "9", "10[]"))
	if err != nil {
		t.Fatal(err)
	}
	schedulertest.CheckJobs(t, jobs, "6.pbs success exit 0", "8.pbs running", "9.pbs held (user hold)", "10[1].pbs success exit 0", "10[2].pbs failed nonzero_exit exit 1")
	if ok := jobs[0]; ok.EndTime.IsZero() || ok.Cpus != 2 || ok.MemMB != 100 || !strings.HasPrefix(ok.Stdout, "/home/") || !strings.HasSuffix(ok.Stdout, "/s6/ok.o6") {
		t.Errorf("ended job = %+v", ok)
	}
	if hybrid := jobs[1]; hybrid.Ranks != 2 || hybrid.CpusPerRank != 1 || hybrid.RanksPerNode != 2 || hybrid.TimeLimit != 5*time.Minute {
		t.Errorf("2 ranks on 1 node = %+v", hybrid)
	}
	if task := jobs[4]; task.ArrayIndex != "2" || !strings.HasSuffix(task.Stdout, "/arr.o10.2") {
		t.Errorf("task = %+v", task)
	}
}

// A listing has the user's own jobs that are not over, and no row for an array beside its tasks.
func TestPbsListing(t *testing.T) {
	p, calls := recordedPbs(t, "openpbs23.json", "")
	jobs, err := p.ListJobs(t.Context(), model.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, j := range jobs {
		ids = append(ids, j.ID.String())
	}
	if want := []string{"3.head", "4.head", "5.head", "7[2].head", "7[3].head", "10.head"}; !reflect.DeepEqual(ids, want) {
		t.Errorf("listed %v, want %v", ids, want)
	}
	if n := schedulertest.CountCalls(t, calls); n != 1 {
		t.Errorf("%d calls, want 1", n)
	}

	others := &pbsClient{qstatBin: schedulertest.FakeTool(t, `echo '{"Jobs":{"5.srv":{"Job_Owner":"nobody-else@srv","job_state":"R"}}}'`)}
	if jobs, err := others.ListJobs(t.Context(), model.ListOptions{}); err != nil || len(jobs) != 0 {
		t.Errorf("another user's job is listed: %+v, %v", jobs, err)
	}
	jobs, err = others.LookupJobs(t.Context(), schedulertest.JobIDs(t, Kind, "5"))
	if err != nil {
		t.Fatal(err)
	}
	schedulertest.CheckJobs(t, jobs, "5 notfound")
}

// The time a running job has used is counted by the server's clock, since PBS updates its own figure now and then.
func TestPbsElapsed(t *testing.T) {
	start := time.Date(2026, 12, 31, 1, 0, 0, 0, time.Local)
	job := pbsJob{State: "R", Started: start.Format(time.ANSIC), Used: map[string]pbsValue{"walltime": "00:00:00"}}
	if j := job.info(model.JobID{Job: "1"}, start.Unix()+90); j.Elapsed != 90*time.Second {
		t.Errorf("running = %v", j.Elapsed)
	}
	job.State, job.Used = "S", map[string]pbsValue{"walltime": "00:00:40"}
	if j := job.info(model.JobID{Job: "1"}, start.Unix()+90); j.Elapsed != 40*time.Second {
		t.Errorf("suspended = %v", j.Elapsed)
	}
}

func TestPbsTaskOfAHeldArray(t *testing.T) {
	for substate, want := range map[string]model.JobState{"20": model.JobHeld, "22": model.JobPending} {
		jobs := pbsJobs{Jobs: map[string]pbsJob{
			"7[].srv":  {State: "H", Substate: pbsValue(substate)},
			"7[1].srv": {State: "R", Substate: "42"},
			"7[2].srv": {State: "Q", Substate: "10"},
		}}.list()
		if len(jobs) != 2 || jobs[0].State != model.JobRunning || jobs[1].State != want {
			t.Errorf("tasks of an array with substate %s = %+v, want running and %s", substate, jobs, want)
		}
	}
}

func TestPbsJobState(t *testing.T) {
	for _, c := range []struct {
		state, substate, exit string
		want                  model.JobState
	}{
		{"Q", "", "", model.JobPending}, {"H", "", "", model.JobPending}, {"H", "22", "", model.JobPending},
		{"H", "20", "", model.JobHeld}, {"Q", "20", "", model.JobHeld},
		{"R", "", "", model.JobRunning}, {"E", "", "", model.JobRunning}, {"S", "", "", model.JobSuspended},
		{"B", "70", "1", model.JobRunning}, // an array has an Exit_status while it runs
		{"F", "92", "0", model.JobSuccess}, {"X", "92", "0", model.JobSuccess},
		{"F", "93", "271", model.JobFailed}, {"X", "93", "1", model.JobFailed},
		{"F", "91", "271", model.JobCancelled}, {"F", "92", "", model.JobCancelled},
		{"?", "", "", model.JobUnknown}, {"", "", "", model.JobUnknown},
	} {
		if got := (pbsJob{State: c.state, Substate: pbsValue(c.substate), ExitStatus: pbsValue(c.exit)}).state(); got != c.want {
			t.Errorf("%s/%s/%s = %v, want %v", c.state, c.substate, c.exit, got, c.want)
		}
	}
}

// 271 is a kill by PBS, for a limit on a release that does not say which.
func TestPbsExitStatus(t *testing.T) {
	for exit, want := range map[string]string{
		"-29": "1 failed timeout", "-27": "1 failed out_of_memory", "271": "1 failed", "-3": "1 failed (why)",
		"200": "1 failed nonzero_exit exit 200", "137": "1 failed nonzero_exit exit 137 signal 9",
	} {
		job := pbsJob{State: "F", Substate: "93", ExitStatus: pbsValue(exit), Comment: "why"}
		if got := schedulertest.JobLine(job.info(model.JobID{Job: "1"}, 0)); got != want {
			t.Errorf("%s = %q, want %q", exit, got, want)
		}
	}
}

// PBS Pro 19.0.0 does not name a job that has finished.
func TestPbsCancel(t *testing.T) {
	for _, c := range []struct {
		name, body string
		ids        []string
		want       string
	}{
		{"all", "", []string{"1.srv", "2.srv"}, "1.srv sent, 2.srv sent"},
		{"one is gone", "echo 'qdel: Unknown Job Id 2.srv' >&2; exit 153", []string{"1.srv", "2.srv"}, "1.srv sent, 2.srv error"},
		{"no server name given", "echo 'qdel: Unknown Job Id 2.srv' >&2; exit 153", []string{"2"}, "2 error"},
		{"finished, not named", "echo 'qdel: Job has finished' >&2; exit 35", []string{"1.srv"}, "1.srv error"},
		{"one finished, not named", "echo 'qdel: Job has finished' >&2; exit 35", []string{"1.srv", "2.srv"}, "1.srv sent, 2.srv sent"},
		{"server stopped", "echo 'qdel: cannot connect to server srv (errno=111)' >&2; exit 111", []string{"1.srv", "2.srv"}, "1.srv error, 2.srv error"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, calls := schedulertest.Tools(t, map[string]string{"qsub": "", "qdel": c.body})
			results, err := newPbsClient(filepath.Join(dir, "qsub")).Cancel(t.Context(), schedulertest.JobIDs(t, Kind, c.ids...))
			var got []string
			for _, r := range results {
				got = append(got, r.ID.String()+" "+string(r.Outcome))
			}
			if err != nil || strings.Join(got, ", ") != c.want {
				t.Errorf("got %v, %v; want %s", got, err, c.want)
			}
			if n := schedulertest.CountCalls(t, calls); n != 1 {
				t.Errorf("%d calls, want 1", n)
			}
		})
	}
}
