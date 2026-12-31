package model

import (
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"
)

func task(array, id string, state JobState) JobInfo {
	return JobInfo{ID: JobID{Job: array, Task: array + "_" + id}, ArrayIndex: id, Name: "count", State: state, Cpus: 4, NodeList: []string{"n1"}, NodeCount: 1}
}

func TestGroupArrayTasks(t *testing.T) {
	jobs := []JobInfo{
		task("9", "3", JobPending), task("9", "10", JobRunning), task("9", "2", JobRunning), task("9", "4", JobPending),
		{ID: JobID{Job: "7"}, Name: "plain", State: JobRunning},
	}
	got := GroupArrayTasks(jobs, false)
	if len(got) != 2 {
		t.Fatalf("got %d rows, want the array and the plain job", len(got))
	}
	array := got[0]
	if array.ID != (JobID{Job: "9"}) || array.IsTask() || !array.IsArray() {
		t.Errorf("array row = %+v, want ID 9, an array and not a task", array)
	}
	if array.State != JobRunning || array.Cpus != 4 {
		t.Errorf("state = %q, cpus = %d: running while any task runs, per-task figures kept", array.State, array.Cpus)
	}
	if array.NodeList != nil || array.NodeCount != 0 {
		t.Errorf("an array has no node: %v, %d", array.NodeList, array.NodeCount)
	}
	if !slices.Equal(array.Tasks.Running, []JobID{{"9", "9_2"}, {"9", "9_10"}}) || !slices.Equal(array.Tasks.Pending, []JobID{{"9", "9_3"}, {"9", "9_4"}}) {
		t.Errorf("tasks = %+v, want the IDs in task order", array.Tasks)
	}
	if got[1].ID != (JobID{Job: "7"}) || got[1].IsArray() {
		t.Errorf("plain job = %+v, want it unchanged", got[1])
	}
}

func TestGroupArrayTasksUnitesTheDependenciesOfWaitingTasks(t *testing.T) {
	waiting := func(id string, deps ...JobDependency) JobInfo {
		j := task("9", id, JobPending)
		j.DependsOn = deps
		return j
	}
	met := JobDependency{Type: "afterok", JobID: "5_*", Satisfied: true}
	open := JobDependency{Type: "afterok", JobID: "5_*"}
	extra := JobDependency{Type: "afterany", JobID: "6"}
	running := task("9", "1", JobRunning)

	tests := []struct {
		name string
		jobs []JobInfo
		want []JobDependency
	}{
		{"same list counts once", []JobInfo{running, waiting("2", open), waiting("3", open)}, []JobDependency{open}},
		{"a parent of one task is kept", []JobInfo{waiting("2", open), waiting("3", open, extra)}, []JobDependency{open, extra}},
		{"met only when met in every task", []JobInfo{waiting("2", met), waiting("3", open)}, []JobDependency{open}},
		{"failed in any task", []JobInfo{waiting("2", open), waiting("3", JobDependency{Type: "afterok", JobID: "5_*", Failed: true})},
			[]JobDependency{{Type: "afterok", JobID: "5_*", Failed: true}}},
		{"no waiting task", []JobInfo{running}, nil},
	}
	for _, tt := range tests {
		if got := GroupArrayTasks(tt.jobs, false)[0].DependsOn; !slices.Equal(got, tt.want) {
			t.Errorf("%s: DependsOn = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestGroupArrayTasksAllPendingIsPending(t *testing.T) {
	got := GroupArrayTasks([]JobInfo{task("9", "1", JobPending), task("9", "2", JobPending)}, false)
	if len(got) != 1 || got[0].State != JobPending || len(got[0].Tasks.Running) != 0 {
		t.Errorf("got %+v, want one pending array with no running task", got)
	}
}

func TestSortJobsByNumber(t *testing.T) {
	jobs := []JobInfo{{ID: JobID{Job: "10"}}, {ID: JobID{Job: "9"}}, {ID: JobID{Job: "9", Task: "9_10"}}, {ID: JobID{Job: "9", Task: "9_2"}}, {ID: JobID{Job: "x1"}}, {ID: JobID{Job: "100"}}}
	SortJobs(jobs)
	var ids []string
	for _, j := range jobs {
		ids = append(ids, j.ID.String())
	}
	if want := []string{"9", "9_2", "9_10", "10", "100", "x1"}; !slices.Equal(ids, want) {
		t.Errorf("order = %v, want %v", ids, want)
	}
}

func TestArrayStateOfEndedTasks(t *testing.T) {
	tests := []struct {
		name   string
		states []JobState
		want   JobState
	}{
		{"all succeeded", []JobState{JobSuccess, JobSuccess}, JobSuccess},
		{"one failed", []JobState{JobSuccess, JobFailed, JobCancelled}, JobFailed},
		{"one cancelled", []JobState{JobSuccess, JobCancelled}, JobCancelled},
		{"one could not be read", []JobState{JobSuccess, JobUnknown}, JobUnknown},
		{"a task still pending", []JobState{JobFailed, JobPending}, JobPending},
		{"a task held", []JobState{JobSuccess, JobHeld}, JobHeld},
		{"a task that waits and one held", []JobState{JobHeld, JobPending}, JobPending},
		{"a task suspended", []JobState{JobHeld, JobPending, JobSuspended}, JobSuspended},
		{"a task running, one suspended", []JobState{JobSuspended, JobRunning}, JobRunning},
		{"a task running", []JobState{JobFailed, JobPending, JobRunning}, JobRunning},
	}
	for _, tt := range tests {
		var jobs []JobInfo
		for i, s := range tt.states {
			jobs = append(jobs, task("9", strconv.Itoa(i+1), s))
		}
		if got := GroupArrayTasks(jobs, true)[0].State; got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestArrayTimesNeedEveryTask(t *testing.T) {
	submit := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	mk := func(id string, state JobState, startMin, endMin int) JobInfo {
		j := task("9", id, state)
		j.SubmitTime = submit
		if startMin > 0 {
			j.StartTime = submit.Add(time.Duration(startMin) * time.Minute)
		}
		if endMin > 0 {
			j.EndTime = submit.Add(time.Duration(endMin) * time.Minute)
		}
		return j
	}
	jobs := []JobInfo{mk("1", JobSuccess, 2, 10), mk("2", JobFailed, 1, 30), mk("3", JobSuccess, 3, 20)}

	listing := GroupArrayTasks(jobs, false)[0]
	if !listing.StartTime.IsZero() || !listing.EndTime.IsZero() || listing.Source != SourceQueue {
		t.Errorf("a listing sees part of the array: %+v", listing)
	}
	done := GroupArrayTasks(jobs, true)[0]
	if done.StartTime != submit.Add(time.Minute) || done.EndTime != submit.Add(30*time.Minute) || done.Source != SourceHistory {
		t.Errorf("start = %v, end = %v: the first start and the last end", done.StartTime, done.EndTime)
	}
	open := append(jobs, mk("4", JobRunning, 5, 0))
	if got := GroupArrayTasks(open, true)[0]; !got.EndTime.IsZero() || got.StartTime != submit.Add(time.Minute) {
		t.Errorf("a task still runs, so the array has no end: %+v", got)
	}
}

// Every caller that frees a lock or closes a run asks Gone, so an unknown, a held and a suspended job are not.
func TestJobStateSaysWaitingStartedOrGone(t *testing.T) {
	for state, want := range map[JobState][3]bool{
		JobPending: {true, false, false}, JobHeld: {true, false, false},
		JobRunning: {false, true, false}, JobSuspended: {false, true, false},
		JobUnknown: {}, "": {},
		JobSuccess: {false, false, true}, JobFailed: {false, false, true}, JobCancelled: {false, false, true}, JobNotFound: {false, false, true},
	} {
		if got := [3]bool{state.Waiting(), state.Started(), state.Gone()}; got != want || state.Active() != (want[0] || want[1]) {
			t.Errorf("%q: waiting, started, gone = %v, want %v; active = %v", state, got, want, state.Active())
		}
	}
}

// A job is found by either form of its ID, and is named by the scheduler's.
func TestResolveIDs(t *testing.T) {
	jobs := []JobInfo{
		{ID: JobID{Job: "5.srv"}, Alias: JobID{Job: "5"}},
		{ID: JobID{Job: "7[].srv", Task: "7[2].srv"}, Alias: JobID{Job: "7[]", Task: "7[2]"}},
	}
	in := []JobID{{Job: "5"}, {Job: "7[]"}, {Job: "7[]", Task: "7[2]"}, {Job: "5.srv"}, {Job: "9"}}
	want := []JobID{{Job: "5.srv"}, {Job: "7[].srv"}, {Job: "7[].srv", Task: "7[2].srv"}, {Job: "5.srv"}, {Job: "9"}}
	if got := ResolveIDs(in, jobs); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	gone := func(JobID) JobState { return JobNotFound }
	if got := AnswerIDs(in, jobs, gone); len(got) != 3 || got[0].ID != want[0] || got[1].ID != want[2] || got[2].State != JobNotFound {
		t.Errorf("each job once, then the ID nobody has: %+v", got)
	}
}
