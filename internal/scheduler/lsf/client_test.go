package lsf

import (
	"context"
	"reflect"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/scheduler/schedulertest"
)

func TestLsfStates(t *testing.T) {
	const header = "JOBID   USER    STAT  QUEUE      FROM_HOST   EXEC_HOST   JOB_NAME   SUBMIT_TIME\n"
	for name, tc := range map[string]struct {
		body    string
		want    model.JobState
		wantErr bool
	}{
		"waiting":                 {"echo '" + header + "7  u  PEND  normal  h  -  j  Dec 27 19:13'", model.JobPending, false},
		"ended with an error":     {"echo '" + header + "7  u  EXIT  normal  h  -  j  Dec 27 19:13'", model.JobFailed, false},
		"forgotten, exit 0":       {"echo 'Job <7> is not found' >&2", model.JobNotFound, false},
		"forgotten, exit 255":     {"echo 'Job <7> is not found' >&2; exit 255", model.JobNotFound, false},
		"another job's not found": {"echo 'Job <77> is not found' >&2; exit 255", model.JobUnknown, true},
		"LSF is down":             {"echo 'LSF is down. Please wait ...' >&2; exit 255", model.JobUnknown, true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := model.StateOf(t.Context(), &lsfClient{bjobsBin: schedulertest.FakeTool(t, tc.body)}, "7")
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("state = %s, %v, want %s, error %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestParseLsfVersion(t *testing.T) {
	for out, want := range map[string]string{
		"IBM Spectrum LSF 10.1.0.0 build 602464, May 13 2025\nCopyright IBM Corp. 1992, 2016.\n\n  binary type: linux3.10": "10.1.0.0",
		"Platform LSF 9.1.3.0, Jul 04 2014\nCopyright":                                                                     "9.1.3.0",
		"something else\nmore": "something else",
	} {
		if got := parseLsfVersion(out); got != want {
			t.Errorf("version = %q, want %q", got, want)
		}
	}
}

func TestLsfJobState(t *testing.T) {
	for stat, want := range map[string]model.JobState{
		"PEND": model.JobPending, "PSUSP": model.JobHeld, "RUN": model.JobRunning, "USUSP": model.JobSuspended, "SSUSP": model.JobSuspended, "UNKWN": model.JobRunning,
		"DONE": model.JobSuccess, "EXIT": model.JobFailed, "ZOMBI": model.JobRunning, "OTHER": model.JobUnknown,
	} {
		if got := lsfJobState("JOBID USER STAT QUEUE\n12 me " + stat + " normal\n"); got != want {
			t.Errorf("lsfJobState(%s) = %v, want %v", stat, got, want)
		}
	}
}

// An array has a row for each task, and its first one may have ended.
func TestLsfArrayStateReadsEveryTask(t *testing.T) {
	head := "LSF is down. Please wait ...\nJOBID USER STAT QUEUE FROM_HOST EXEC_HOST JOB_NAME\n"
	for rows, want := range map[string]model.JobState{
		"7 me DONE normal head head a[1]\n7 me RUN normal head head a[2]\n": model.JobRunning,
		"7 me DONE normal head 4*n1\n                        4*n2 a[1]\n":   model.JobSuccess,
		"": model.JobUnknown,
	} {
		if got := lsfJobState(head + rows); got != want {
			t.Errorf("%q = %v, want %v", rows, got, want)
		}
	}
}

// bjobs says EXIT for a job between two runs and for a cancelled one. Only the reason tells them from a failure.
func TestLsfExitReasonDecidesTheState(t *testing.T) {
	for reason, want := range map[string]model.JobState{
		"TERM_REQUEUE_OWNER: job killed and requeued by owner": model.JobPending,
		"TERM_OWNER: job killed by owner":                      model.JobCancelled,
		"-":                                                    model.JobFailed,
	} {
		bjobs := schedulertest.FakeTool(t, `case "$*" in *exit_reason*) echo "12 me EXIT `+reason+`";; *) echo "12 me EXIT normal";; esac`)
		id := schedulertest.JobIDs(t, Kind, "12")
		if got, err := (&lsfClient{bjobsBin: bjobs}).States(context.Background(), id); err != nil || got[id[0]] != want {
			t.Errorf("%s: %v, %v; want %v", reason, got, err, want)
		}
	}
	old := schedulertest.FakeTool(t, `case "$*" in *exit_reason*) echo "bad option" >&2; exit 255;; *) echo "12 me EXIT normal";; esac`)
	id := schedulertest.JobIDs(t, Kind, "12")
	if got, err := (&lsfClient{bjobsBin: old}).States(context.Background(), id); err != nil || got[id[0]] != model.JobFailed {
		t.Errorf("a bjobs without exit_reason: %v, %v; want failed", got, err)
	}
}

func TestLsfJobIDs(t *testing.T) {
	schedulertest.CheckJobIDs(t, Kind, "647", "647[2]", "647[10]", "", "abc", "647[]", "647_2", "647.2", "647[1-3]")
}

func TestLsfToolFailureIsNoAnswer(t *testing.T) {
	schedulertest.CheckNoAnswer(t, Kind, "bjobs", "bkill")
}

// --- LSF --------------------------------------------------------------------

func TestBuildLsfDepCondition(t *testing.T) {
	tests := []struct {
		name string
		deps []model.Dependency
		want string
	}{
		{
			name: "no deps",
			deps: nil,
			want: "",
		},
		{
			name: "empty deps slice",
			deps: []model.Dependency{},
			want: "",
		},
		{
			name: "dep with no job IDs",
			deps: []model.Dependency{{Type: model.DependencyAfterOK, JobIDs: nil}},
			want: "",
		},
		{
			name: "afterok → done()",
			deps: []model.Dependency{{Type: model.DependencyAfterOK, JobIDs: []string{"123"}}},
			want: "done(123)",
		},
		{
			name: "afternotok → exit()",
			deps: []model.Dependency{{Type: model.DependencyAfterNotOK, JobIDs: []string{"456"}}},
			want: "exit(456)",
		},
		{
			name: "afterany → ended()",
			deps: []model.Dependency{{Type: model.DependencyAfterAny, JobIDs: []string{"789"}}},
			want: "ended(789)",
		},
		{
			name: "afterok multiple IDs (separate done() per ID)",
			deps: []model.Dependency{{Type: model.DependencyAfterOK, JobIDs: []string{"1", "2", "3"}}},
			want: "done(1) && done(2) && done(3)",
		},
		{
			name: "mixed types",
			deps: []model.Dependency{
				{Type: model.DependencyAfterOK, JobIDs: []string{"100", "101"}},
				{Type: model.DependencyAfterNotOK, JobIDs: []string{"200"}},
				{Type: model.DependencyAfterAny, JobIDs: []string{"300"}},
			},
			want: "done(100) && done(101) && exit(200) && ended(300)",
		},
		{
			name: "afternotok and afterany only",
			deps: []model.Dependency{
				{Type: model.DependencyAfterNotOK, JobIDs: []string{"10"}},
				{Type: model.DependencyAfterAny, JobIDs: []string{"20"}},
			},
			want: "exit(10) && ended(20)",
		},
		{
			name: "unknown type defaults to done()",
			deps: []model.Dependency{{Type: "unknown", JobIDs: []string{"99"}}},
			want: "done(99)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildLsfDepCondition(tt.deps)
			if got != tt.want {
				t.Errorf("buildLsfDepCondition() = %q; want %q", got, tt.want)
			}
		})
	}
}

// --- LSF submit args (-ti) -------------------------------------------------------

func TestBuildLsfArgs(t *testing.T) {
	tests := []struct {
		name string
		deps []model.Dependency
		want []string
	}{
		{
			name: "no deps — no -ti",
			deps: nil,
			want: nil,
		},
		{
			name: "empty deps — no -ti",
			deps: []model.Dependency{},
			want: nil,
		},
		{
			name: "dep with no IDs — no -ti",
			deps: []model.Dependency{{Type: model.DependencyAfterOK, JobIDs: nil}},
			want: nil,
		},
		{
			name: "afterok dep — includes -ti",
			deps: []model.Dependency{{Type: model.DependencyAfterOK, JobIDs: []string{"123"}}},
			want: []string{"-w", "done(123)", "-ti"},
		},
		{
			name: "mixed deps — includes -ti",
			deps: []model.Dependency{
				{Type: model.DependencyAfterOK, JobIDs: []string{"100"}},
				{Type: model.DependencyAfterNotOK, JobIDs: []string{"200"}},
				{Type: model.DependencyAfterAny, JobIDs: []string{"300"}},
			},
			want: []string{"-w", "done(100) && exit(200) && ended(300)", "-ti"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildLsfArgs(tt.deps)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("buildLsfArgs() = %v; want %v", got, tt.want)
			}
		})
	}
}
