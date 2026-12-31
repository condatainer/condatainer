package model

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// JobState is where a job is in its life. The words are the ones the jobs table and JSON print.
type JobState string

const (
	JobPending   JobState = "pending"   // waits to start, again when it ran before
	JobHeld      JobState = "held"      // waits until a user or an admin releases it
	JobRunning   JobState = "running"   // runs or is ending
	JobSuspended JobState = "suspended" // started, and its processes are stopped until it is resumed
	JobSuccess   JobState = "success"   // ended and did what it was asked
	JobFailed    JobState = "failed"    // ended with an error, or the scheduler ended it
	JobCancelled JobState = "cancelled" // a user or the scheduler withdrew it
	JobNotFound  JobState = "notfound"  // the scheduler has no record of the ID
	JobUnknown   JobState = "unknown"   // the scheduler reported a state that has no mapping
)

// Waiting reports whether the job has to start before it does anything more.
func (s JobState) Waiting() bool { return s == JobPending || s == JobHeld }

// Started reports whether the job is on a node, running or suspended.
func (s JobState) Started() bool { return s == JobRunning || s == JobSuspended }

// Active reports whether the job is in the queue or on a node.
func (s JobState) Active() bool { return s.Waiting() || s.Started() }

// Gone reports whether the job will not run any more. A job in state JobUnknown is neither active nor gone.
func (s JobState) Gone() bool { return s == JobNotFound || s.Ended() }

// Ended reports whether the scheduler says how the job ended.
func (s JobState) Ended() bool { return s == JobSuccess || s == JobFailed || s == JobCancelled }

// StateOf is the state of the job whose ID is text, JobUnknown when the scheduler gave none.
func StateOf(ctx context.Context, s Client, text string) (JobState, error) {
	id, err := s.Kind().readID(text)
	if err != nil {
		return JobUnknown, err
	}
	states, err := s.States(ctx, []JobID{id})
	if err != nil {
		return JobUnknown, err
	}
	if state, ok := states[id]; ok {
		return state, nil
	}
	return JobUnknown, nil
}

// CancelOne cancels the job whose ID is text. A cancel the scheduler refused is an error with its message.
func CancelOne(ctx context.Context, s Client, text string) error {
	id, err := s.Kind().readID(text)
	if err != nil {
		return err
	}
	results, err := s.Cancel(ctx, []JobID{id})
	if err != nil {
		return err
	}
	for _, r := range results {
		if r.Outcome != CancelSent {
			return fmt.Errorf("%s job %s was not cancelled: %s", s.Kind().Type, r.ID, r.Message)
		}
	}
	return nil
}

// JobGpu is a GPU type a job holds or asks for, and how many.
type JobGpu struct {
	Type  string
	Count int
}

// JobDependency is one parent of a job. Type is the scheduler's word for the rule, such as
// DependencyAfterOK or "singleton". JobID is empty for a rule with no parent job.
// Satisfied is true once the rule holds, and Failed is true once it can never hold.
type JobDependency struct {
	Type      string
	JobID     string
	Satisfied bool
	Failed    bool
}

// ArrayTasks lists the tasks of an array by what became of them, by ID.
// Other holds the tasks whose state could not be read.
type ArrayTasks struct {
	Running   []JobID
	Suspended []JobID
	Pending   []JobID
	Held      []JobID
	Success   []JobID
	Failed    []JobID
	Cancelled []JobID
	Other     []JobID
}

// Total is how many tasks the array has.
func (a ArrayTasks) Total() int {
	return len(a.Running) + len(a.Suspended) + len(a.Pending) + len(a.Held) + len(a.Success) + len(a.Failed) + len(a.Cancelled) + len(a.Other)
}

// Why a job failed. A job the scheduler ended has one of these and no exit code, since the code it would
// carry is the scheduler's own kill.
const (
	FailureNonzeroExit = "nonzero_exit"
	FailureTimeout     = "timeout"
	FailureOutOfMemory = "out_of_memory"
	FailureNodeFailure = "node_failure"
	FailurePreempted   = "preempted"
	FailureDeadline    = "deadline"
)

// Where a JobInfo came from: the queue, the scheduler's record of finished jobs, or a log.
const (
	SourceQueue   = "queue"
	SourceHistory = "history"
)

// JobInfo is a job as the scheduler reports it. A figure the scheduler does not report is left zero.
//   - Alias is another form of the ID that names the same job, such as one without the server. It is zero when the ID has one form.
//   - ArrayIndex is the index of a task in its array, "" for any other job.
//   - An array is one JobInfo with the array's ID and Tasks set. Its Cpus, MemMB and TimeLimit are per task.
//   - Reason is why the job waits, is held or is suspended, or why the scheduler ended it, in the scheduler's words.
//   - Cpus, MemMB and Gpus are the request while a job waits and the allocation once it runs.
//     MemMB is the total over every node.
//   - Elapsed is the time a job has run. TimeLimit is the longest it may run, or TimeUnlimited.
type JobInfo struct {
	ID         JobID
	Alias      JobID
	ArrayIndex string
	Name       string
	State      JobState
	Reason     string
	Partitions []string

	NodeList  []string
	NodeCount int
	Cpus      int
	MemMB     int64
	Gpus      []JobGpu

	// Ranks and CpusPerRank describe a job that runs several processes. Both are zero otherwise.
	// RanksPerNode is set only when the user fixed the ranks per node, so every node has that many.
	// Otherwise the scheduler places the ranks, and the split over the nodes is not known.
	Ranks        int
	CpusPerRank  int
	RanksPerNode int

	Elapsed       time.Duration
	TimeLimit     time.Duration
	TimeUnlimited bool
	SubmitTime    time.Time
	StartTime     time.Time
	EndTime       time.Time

	DependsOn []JobDependency
	Stdout    string
	Stderr    string
	Tasks     *ArrayTasks

	// What is known of a job that ended. Failure is set only on a failed job. ExitCode and ExitSignal
	// are set only when the job's own program ended it. CpuTime is the CPU time all its processes used,
	// and PeakMemMB the highest memory one step reached, a lower bound.
	Failure    string
	ExitCode   *int
	ExitSignal *int
	CpuTime    *time.Duration
	PeakMemMB  int64
	Source     string
}

// IsTask reports whether the job is one task of an array.
func (j JobInfo) IsTask() bool { return j.ID.IsTask() }

// IsArray reports whether the job is an array standing for its tasks.
func (j JobInfo) IsArray() bool { return j.Tasks != nil }

// Named reports whether id names the job, or the array it is a task of, in either form of the ID.
func (j JobInfo) Named(id JobID) bool { return id.Covers(j.ID) || id.Covers(j.Alias) }

// ResolveIDs is ids with each one that a job in jobs has as its alias in the form of that job's ID.
// An ID that names none of the jobs stays as it is.
func ResolveIDs(ids []JobID, jobs []JobInfo) []JobID {
	forms := map[JobID]JobID{}
	for _, j := range jobs {
		if j.Alias != (JobID{}) {
			forms[j.Alias], forms[j.Alias.Whole()] = j.ID, j.ID.Whole()
		}
	}
	out := make([]JobID, len(ids))
	for i, id := range ids {
		out[i] = id
		if form, ok := forms[id]; ok {
			out[i] = form
		}
	}
	return out
}

// AnswerIDs is the jobs that each ID names, in the order of ids and each job once.
// An ID that names none of jobs has one entry, with the state that missing gives it.
func AnswerIDs(ids []JobID, jobs []JobInfo, missing func(JobID) JobState) []JobInfo {
	var out []JobInfo
	seen := map[JobID]bool{}
	for _, id := range ids {
		found := false
		for _, j := range jobs {
			if !j.Named(id) {
				continue
			}
			found = true
			if !seen[j.ID] {
				seen[j.ID] = true
				out = append(out, j)
			}
		}
		if !found && !seen[id] {
			seen[id] = true
			out = append(out, JobInfo{ID: id, State: missing(id)})
		}
	}
	return out
}

// StatesOf is the state of each ID from jobs, that of its tasks together for an array.
// An ID that names none of jobs has the state that missing gives it.
func StatesOf(ids []JobID, jobs []JobInfo, missing func(JobID) JobState) map[JobID]JobState {
	states := make(map[JobID]JobState, len(ids))
	for _, id := range ids {
		var tasks ArrayTasks
		for _, j := range jobs {
			if j.Named(id) {
				tasks.Add(j)
			}
		}
		if tasks.Total() == 0 {
			states[id] = missing(id)
		} else {
			states[id] = tasks.State()
		}
	}
	return states
}

// ListOptions says how much of each job a listing reads.
// Full asks for the times, the log paths and the process layout, which a table does not show.
type ListOptions struct {
	Full bool
}

// CancelOutcome is what became of one ID passed to Cancel.
type CancelOutcome string

const (
	CancelSent     CancelOutcome = "sent"     // the scheduler took the cancel and reported no error
	CancelNotFound CancelOutcome = "notfound" // the ID is not one of the user's jobs
	CancelError    CancelOutcome = "error"    // the scheduler refused it, and Message says why
)

// CancelResult is the outcome for one ID. Message is the scheduler's own, set for CancelError.
type CancelResult struct {
	ID      JobID
	Outcome CancelOutcome
	Message string
}

// GroupArrayTasks folds the task rows of each array into one row that sorts its tasks by what became of them.
//   - The row takes the first task's name and per-task figures, and the earliest submit time.
//   - Its dependencies are those of the tasks that wait, each parent once.
//   - Its state is the first that a task has of running, suspended, pending, held, failed, unknown,
//     cancelled and success.
//   - complete says the rows hold every task. Then the row has the first task's start and, once every
//     task has ended, the last task's end. A listing sees only the tasks still in the queue, so it has neither.
//
// A job that is not a task is kept as it is.
func GroupArrayTasks(jobs []JobInfo, complete bool) []JobInfo {
	var out []JobInfo
	at := map[JobID]int{}
	for _, j := range jobs {
		if !j.IsTask() {
			out = append(out, j)
			continue
		}
		i, seen := at[j.ID.Whole()]
		if !seen {
			array := j
			array.ID, array.Alias, array.ArrayIndex = j.ID.Whole(), j.Alias.Whole(), ""
			array.Tasks = &ArrayTasks{}
			array.NodeList, array.NodeCount = nil, 0
			array.Elapsed, array.StartTime, array.EndTime = 0, time.Time{}, time.Time{}
			array.Failure, array.ExitCode, array.ExitSignal, array.CpuTime, array.PeakMemMB = "", nil, nil, nil, 0
			array.Reason, array.DependsOn = "", nil
			array.Source = SourceQueue
			at[j.ID.Whole()] = len(out)
			out = append(out, array)
			i = len(out) - 1
		}
		array := &out[i]
		array.Tasks.Add(j)
		if j.State.Waiting() {
			array.DependsOn = mergeDependencies(array.DependsOn, j.DependsOn)
		}
		if array.Name == "" {
			array.Name = j.Name
		}
		if !j.SubmitTime.IsZero() && (array.SubmitTime.IsZero() || j.SubmitTime.Before(array.SubmitTime)) {
			array.SubmitTime = j.SubmitTime
		}
		if complete {
			array.Source = SourceHistory
			if !j.StartTime.IsZero() && (array.StartTime.IsZero() || j.StartTime.Before(array.StartTime)) {
				array.StartTime = j.StartTime
			}
			if j.EndTime.After(array.EndTime) {
				array.EndTime = j.EndTime
			}
		}
	}
	for i := range out {
		t := out[i].Tasks
		if t == nil {
			continue
		}
		for _, ids := range [][]JobID{t.Running, t.Suspended, t.Pending, t.Held, t.Success, t.Failed, t.Cancelled, t.Other} {
			slices.SortStableFunc(ids, CompareJobIDs)
		}
		out[i].State = t.State()
		if out[i].State.Active() {
			out[i].EndTime = time.Time{}
		}
	}
	return out
}

// mergeDependencies adds the parents in more to those in have. A parent is matched by type and job ID.
// It holds only when it holds in both lists, and it can never hold when it can in either.
func mergeDependencies(have, more []JobDependency) []JobDependency {
	out := append([]JobDependency{}, have...)
	for _, d := range more {
		i := slices.IndexFunc(out, func(o JobDependency) bool { return o.Type == d.Type && o.JobID == d.JobID })
		if i < 0 {
			out = append(out, d)
			continue
		}
		out[i].Satisfied = out[i].Satisfied && d.Satisfied
		out[i].Failed = out[i].Failed || d.Failed
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Add files a task under what became of it.
func (a *ArrayTasks) Add(j JobInfo) {
	switch j.State {
	case JobRunning:
		a.Running = append(a.Running, j.ID)
	case JobSuspended:
		a.Suspended = append(a.Suspended, j.ID)
	case JobPending:
		a.Pending = append(a.Pending, j.ID)
	case JobHeld:
		a.Held = append(a.Held, j.ID)
	case JobSuccess:
		a.Success = append(a.Success, j.ID)
	case JobFailed:
		a.Failed = append(a.Failed, j.ID)
	case JobCancelled:
		a.Cancelled = append(a.Cancelled, j.ID)
	default:
		a.Other = append(a.Other, j.ID)
	}
}

// State is the state of an array from its tasks.
func (a ArrayTasks) State() JobState {
	switch {
	case len(a.Running) > 0:
		return JobRunning
	case len(a.Suspended) > 0:
		return JobSuspended
	case len(a.Pending) > 0:
		return JobPending
	case len(a.Held) > 0:
		return JobHeld
	case len(a.Failed) > 0:
		return JobFailed
	case len(a.Other) > 0:
		return JobUnknown
	case len(a.Cancelled) > 0:
		return JobCancelled
	}
	return JobSuccess
}

// SortJobs orders jobs by job ID. The sort is stable.
func SortJobs(jobs []JobInfo) {
	slices.SortStableFunc(jobs, func(a, b JobInfo) int { return CompareJobIDs(a.ID, b.ID) })
}
