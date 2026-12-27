package scheduler

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Every caller that frees a lock or closes a run asks Gone, so an unknown state must be neither.
func TestJobStateActiveAndGone(t *testing.T) {
	for state, want := range map[JobState][2]bool{
		JobPending: {true, false}, JobRunning: {true, false}, JobUnknown: {false, false}, "": {false, false},
		JobSuccess: {false, true}, JobFailed: {false, true}, JobCancelled: {false, true}, JobNotFound: {false, true},
	} {
		if got := [2]bool{state.Active(), state.Gone()}; got != want {
			t.Errorf("%q: active, gone = %v, want %v", state, got, want)
		}
	}
}

func TestSlurmStatesAsksOnceWithoutUserFilters(t *testing.T) {
	t.Setenv("SQUEUE_STATES", "RUNNING")
	t.Setenv("SQUEUE_PARTITION", "elsewhere")
	f := newFakeSlurm(t, "11|11|PENDING\n12|12|COMPLETING\n13|13|COMPLETED\n21|20|FAILED\n20|20|RUNNING\n", 0, "", 0)
	got, err := f.States(context.Background(), []string{"11", "12", "13", "14", "20", "21"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]JobState{
		"11": JobPending, "12": JobRunning, "13": JobSuccess, "14": JobNotFound, "20": JobRunning, "21": JobFailed,
	}
	if !maps.Equal(got, want) {
		t.Errorf("states = %v, want %v", got, want)
	}
	if f.count("squeue") != 1 {
		t.Errorf("calls = %v, want one squeue", f.calls())
	}
	if env, _ := os.ReadFile(filepath.Join(f.dir, "env.squeue")); strings.Contains(string(env), "SQUEUE_") {
		t.Errorf("squeue saw the user's defaults: %q", env)
	}
}

func TestSlurmStatesTellsAGoneJobFromNoAnswer(t *testing.T) {
	ids := []string{"5"}
	gone := newFakeSlurm(t, "slurm_load_jobs error: Invalid job id specified\n", 1, "", 0)
	if got, err := gone.States(context.Background(), ids); err != nil || got["5"] != JobNotFound {
		t.Errorf("an ID with no record: %v, %v", got, err)
	}
	down := newFakeSlurm(t, "slurm_load_jobs error: Unable to contact slurm controller (connect failure)\n", 1, "", 0)
	if got, err := down.States(context.Background(), ids); err == nil || !strings.Contains(err.Error(), "Unable to contact") {
		t.Errorf("no answer: %v, %v; want an error with squeue's message", got, err)
	}
}

func TestPbsAndLsfJobState(t *testing.T) {
	pbs := func(state, extra string) string {
		return "Job Id: 12.srv\n    Job_Name = a\n    job_state = " + state + "\n" + extra
	}
	for out, want := range map[string]JobState{
		pbs("Q", ""): JobPending, pbs("H", ""): JobPending, pbs("R", ""): JobRunning, pbs("E", ""): JobRunning,
		pbs("B", ""): JobRunning, pbs("S", ""): JobRunning,
		pbs("F", "    Exit_status = 0\n"): JobSuccess, pbs("F", "    Exit_status = 271\n"): JobFailed, pbs("F", ""): JobCancelled,
		pbs("F", "    substate = 93\n    Exit_status = 271\n"): JobFailed, pbs("F", "    substate = 91\n    Exit_status = 271\n"): JobCancelled,
		pbs("X", "    substate = 92\n    Exit_status = 0\n"): JobSuccess, pbs("X", "    substate = 93\n    Exit_status = 1\n"): JobFailed,
		pbs("?", ""): JobUnknown, "": JobUnknown,
	} {
		if got := pbsJobState(out); got != want {
			t.Errorf("pbsJobState(%q) = %v, want %v", out, got, want)
		}
	}
	for stat, want := range map[string]JobState{
		"PEND": JobPending, "PSUSP": JobPending, "RUN": JobRunning, "USUSP": JobRunning, "UNKWN": JobRunning,
		"DONE": JobSuccess, "EXIT": JobFailed, "OTHER": JobUnknown,
	} {
		if got := lsfJobState("JOBID USER STAT QUEUE\n12 me " + stat + " normal\n"); got != want {
			t.Errorf("lsfJobState(%s) = %v, want %v", stat, got, want)
		}
	}
}

// The answers of qstat are those of PBS Pro 19.0.0 and OpenPBS 23.06.06.
func TestPbsStatesTellsAGoneJobFromNoAnswer(t *testing.T) {
	const finished = "echo 'qstat: 5.srv Job has finished, use -x or -H to obtain historical job information' >&2; exit 35"
	for _, c := range []struct {
		name, plain, history string
		want                 JobState
		answered             bool
	}{
		{"no record", "echo 'qstat: Unknown Job Id 5.srv' >&2; exit 153", "", JobNotFound, true},
		{"ended well", finished, "printf 'Job Id: 5.srv\n    job_state = F\n    Exit_status = 0\n'", JobSuccess, true},
		{"ended badly", finished, "printf 'Job Id: 5.srv\n    job_state = F\n    Exit_status = 1\n'", JobFailed, true},
		{"left the history meanwhile", finished, "echo 'qstat: Unknown Job Id 5.srv' >&2; exit 153", JobNotFound, true},
		{"server stopped", "echo 'qstat: cannot connect to server srv (errno=111)' >&2; exit 255", "", JobUnknown, false},
		{"the exit status without the words", "exit 153", "", JobUnknown, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			script := "#!/bin/sh\nif [ \"$1\" = -x ]; then\n" + c.history + "\nexit $?\nfi\n" + c.plain + "\n"
			for name, text := range map[string]string{"qsub": "#!/bin/sh\n", "qstat": script} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			state, err := StateOf(context.Background(), newPbsClient(filepath.Join(dir, "qsub")), "5.srv")
			if state != c.want || (err == nil) != c.answered {
				t.Errorf("state = %v, %v; want %v, answered %v", state, err, c.want, c.answered)
			}
		})
	}
}

// A tool that fails in words of its own gave no answer: its job is not taken as gone, and its cancel not as sent.
func TestAFailedToolIsAnError(t *testing.T) {
	dir := t.TempDir()
	tool := func(name, script string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, name := range []string{"qstat", "bjobs", "condor_q", "qdel", "bkill", "condor_rm"} {
		tool(name, fmt.Sprintf("echo '%s: no answer' >&2\nexit 1\n", name))
	}
	for _, s := range []Client{
		newPbsClient(tool("qsub", "")), newLsfClient(tool("bsub", "")), newHTCondorClient(tool("condor_submit", "")),
	} {
		if state, err := StateOf(context.Background(), s, "12"); err == nil || state != JobUnknown || !strings.Contains(err.Error(), "no answer") {
			t.Errorf("%s: state %v, %v; want unknown and the tool's message", s.Kind().Type, state, err)
		}
		if err := CancelOne(context.Background(), s, "12"); err == nil || !strings.Contains(err.Error(), "no answer") {
			t.Errorf("%s: cancel = %v; want the tool's message", s.Kind().Type, err)
		}
	}

	// A deadline of the caller is no answer either.
	tool("qstat", "exec sleep 5\n")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if state, err := StateOf(ctx, newPbsClient(filepath.Join(dir, "qsub")), "12"); err == nil || state != JobUnknown {
		t.Errorf("a caller's deadline: %v, %v", state, err)
	}
}

func TestJobSchedulerIsOfTheJobsType(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	SetActiveScheduler(newSlurmClient("/x/sbatch"))
	t.Cleanup(ClearActiveScheduler)
	if JobScheduler("slurm") == nil || JobScheduler("") == nil {
		t.Error("the active scheduler is not given for its own type")
	}
	if s := JobScheduler("PBS"); s != nil {
		t.Errorf("a PBS job is asked of %s", s.Kind().Type)
	}
}
