package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// fakeJobScheduler lists the jobs it is given and knows no SLURM word. The embedded interface is nil,
// so a call to any other method fails the test loudly.
type fakeJobScheduler struct {
	model.Client
	jobs   []model.JobInfo
	err    error
	calls  int
	full   bool
	lookup func(ids []model.JobID) []model.JobInfo
	looked [][]string

	// cancel answers Cancel. The default sends every ID.
	cancel    func(ids []model.JobID) ([]model.CancelResult, error)
	cancelled [][]string
}

func (f *fakeJobScheduler) Cancel(_ context.Context, ids []model.JobID) ([]model.CancelResult, error) {
	f.cancelled = append(f.cancelled, idTexts(ids))
	if f.cancel != nil {
		return f.cancel(ids)
	}
	results := make([]model.CancelResult, len(ids))
	for i, id := range ids {
		results[i] = model.CancelResult{ID: id, Outcome: model.CancelSent}
	}
	return results, nil
}

// idTexts is the IDs as text.
func idTexts(ids []model.JobID) []string {
	texts := make([]string, len(ids))
	for i, id := range ids {
		texts[i] = id.String()
	}
	return texts
}

func (f *fakeJobScheduler) Kind() *model.Kind {
	return &model.Kind{Type: "FAKE", ParseID: scheduler.KindOf(model.SchedulerSLURM).ParseID}
}
func (f *fakeJobScheduler) Bin() string { return "/fake/bin/fsub" }
func (f *fakeJobScheduler) ListJobs(_ context.Context, opts model.ListOptions) ([]model.JobInfo, error) {
	f.calls++
	f.full = opts.Full
	return f.jobs, f.err
}

func (f *fakeJobScheduler) LookupJobs(_ context.Context, ids []model.JobID) ([]model.JobInfo, error) {
	f.calls++
	f.looked = append(f.looked, idTexts(ids))
	if f.lookup == nil {
		return nil, f.err
	}
	return f.lookup(ids), f.err
}

// notALister is a scheduler without job listing.
type notALister struct{ model.Client }

func (notALister) Kind() *model.Kind { return scheduler.KindOf(model.SchedulerPBS) }

func fakeQueue() []model.JobInfo {
	task := func(id string, state model.JobState) model.JobInfo {
		return model.JobInfo{ID: model.JobID{Job: "30", Task: "30_" + id}, ArrayIndex: id, Name: "Count", State: state, Cpus: 4, MemMB: 16384, TimeLimit: time.Hour, Source: model.SourceQueue}
	}
	return []model.JobInfo{
		{ID: model.JobID{Job: "21"}, Name: "align_sample", State: model.JobRunning, Cpus: 8, MemMB: 65536, TimeLimit: 12 * time.Hour, NodeList: []string{"n1"}, NodeCount: 1, Source: model.SourceQueue},
		{ID: model.JobID{Job: "9"}, Name: "Align_Index", State: model.JobPending, Cpus: 2, MemMB: 4096, TimeLimit: time.Hour, Reason: "Priority", Source: model.SourceQueue},
		task("1", model.JobRunning), task("2", model.JobPending), task("3", model.JobPending),
	}
}

// runJobs runs `scheduler jobs` against sched and returns what it printed.
func runJobs(t *testing.T, sched model.Client, args ...string) (string, error) {
	t.Helper()
	scheduler.SetActiveScheduler(sched)
	t.Cleanup(scheduler.ClearActiveScheduler)
	schedulerJobsTasks, schedulerJobsDetail, schedulerJobsNoTrunc, schedulerJobsJSON = false, false, false, false
	t.Cleanup(func() {
		schedulerJobsTasks, schedulerJobsDetail, schedulerJobsNoTrunc, schedulerJobsJSON = false, false, false, false
	})

	c := schedulerJobsCmd
	c.SetContext(context.Background())
	var out bytes.Buffer
	c.SetOut(&out)
	var rest []string
	for _, a := range args {
		switch a {
		case "--tasks":
			schedulerJobsTasks = true
		case "--detail":
			schedulerJobsDetail = true
		case "--no-trunc":
			schedulerJobsNoTrunc = true
		case "--json":
			schedulerJobsJSON = true
		default:
			rest = append(rest, a)
		}
	}
	err := runSchedulerJobs(c, rest)
	return out.String(), err
}

// rowIDs is the job IDs of a table, or the one ID a detail block starts with. No output is no IDs.
func rowIDs(out string) []string {
	if out == "" {
		return nil
	}
	if !strings.HasPrefix(out, "JOBID") {
		return []string{strings.Fields(out)[0]}
	}
	var ids []string
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n")[1:] {
		ids = append(ids, strings.Fields(line)[0])
	}
	return ids
}

func TestJobsListsTheQueueSortedWithArraysFolded(t *testing.T) {
	f := &fakeJobScheduler{jobs: fakeQueue()}
	out, err := runJobs(t, f)
	if err != nil {
		t.Fatal(err)
	}
	if got := rowIDs(out); strings.Join(got, " ") != "9 21 30" {
		t.Errorf("rows = %v, want 9 21 30 in job ID order", got)
	}
	if !strings.Contains(out, "1 running, ") {
		t.Errorf("the array is one row with its task counts:\n%s", out)
	}
	if f.calls != 1 {
		t.Errorf("%d listings, want one", f.calls)
	}
}

func TestJobsTasksListsEachTask(t *testing.T) {
	out, err := runJobs(t, &fakeJobScheduler{jobs: fakeQueue()}, "--tasks")
	if err != nil {
		t.Fatal(err)
	}
	if got := rowIDs(out); strings.Join(got, " ") != "9 21 30_1 30_2 30_3" {
		t.Errorf("rows = %v", got)
	}
}

func TestJobsSearchTerms(t *testing.T) {
	f := &fakeJobScheduler{jobs: fakeQueue()}
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"align"}, "9 21"},
		{[]string{"ALIGN", "index"}, "9"},
		{[]string{"align", "count"}, ""},
		{[]string{"nomatch"}, ""},
		{[]string{"align_*"}, "9 21"},
		{[]string{"*_index"}, "9"},
		{[]string{"^align_(i|x)"}, "9"},
	} {
		out, err := runJobs(t, f, tt.args...)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(rowIDs(out), " "); got != tt.want {
			t.Errorf("terms %v = %q, want %q", tt.args, got, tt.want)
		}
	}
}

// An empty answer leaves standard output empty and says so on standard error.
func TestJobsWithNothingToShow(t *testing.T) {
	for _, tt := range []struct {
		jobs []model.JobInfo
		args []string
		want string
	}{
		{nil, nil, "You have no waiting or running jobs"},
		{nil, []string{"--detail"}, "You have no waiting or running jobs"},
		{fakeQueue(), []string{"no", "match"}, `None of your waiting or running jobs match "no" and "match"`},
	} {
		var out string
		var err error
		said := captureFile(t, &os.Stderr, func() { out, err = runJobs(t, &fakeJobScheduler{jobs: tt.jobs}, tt.args...) })
		if err != nil || out != "" || !strings.Contains(said, tt.want) {
			t.Errorf("%v: out %q, said %q, err %v", tt.args, out, said, err)
		}
	}
}

// lookupInQueue answers a lookup from fakeQueue, the way a scheduler that still holds every job would.
func lookupInQueue(ids []model.JobID) []model.JobInfo {
	var rows []model.JobInfo
	for _, id := range ids {
		found := false
		for _, j := range fakeQueue() {
			if id.Covers(j.ID) {
				rows = append(rows, j)
				found = true
			}
		}
		if !found {
			rows = append(rows, model.JobInfo{ID: id, State: model.JobNotFound})
		}
	}
	return rows
}

func TestJobsIDsSelectJobsAndTasks(t *testing.T) {
	f := &fakeJobScheduler{lookup: lookupInQueue}
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"21"}, "21"},
		{[]string{"9", "21"}, "9 21"},
		{[]string{"30"}, "30"},
		{[]string{"30_2"}, "30_2"},
		{[]string{"30_2", "21"}, "21 30_2"},
		{[]string{"30", "30_2"}, "30"},
	} {
		out, err := runJobs(t, f, tt.args...)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(rowIDs(out), " "); got != tt.want {
			t.Errorf("IDs %v = %q, want %q", tt.args, got, tt.want)
		}
	}
}

func TestJobsRefusesIDsMixedWithNames(t *testing.T) {
	f := &fakeJobScheduler{jobs: fakeQueue()}
	if _, err := runJobs(t, f, "21", "align"); !errors.Is(err, errMixedJobArgs) {
		t.Errorf("err = %v, want %v", err, errMixedJobArgs)
	}
	if f.calls != 0 {
		t.Error("a refused call must not reach the scheduler")
	}
}

func TestJobsFailedListingIsAnError(t *testing.T) {
	f := &fakeJobScheduler{err: errors.New("Unable to contact slurm controller")}
	out, err := runJobs(t, f)
	if err == nil || !strings.Contains(err.Error(), "Unable to contact") {
		t.Errorf("err = %v, want the scheduler's message", err)
	}
	if out != "" {
		t.Errorf("a failed listing printed %q, never an empty table", out)
	}
}

func TestJobsOnASchedulerWithoutListing(t *testing.T) {
	_, err := runJobs(t, notALister{})
	if err == nil || err.Error() != "listing jobs is not supported on PBS" {
		t.Errorf("err = %v, want the scheduler named as not supported", err)
	}
}

// In a terminal a long name is cut to fit, and --no-trunc keeps it whole.
func TestJobsNoTruncKeepsValuesWhole(t *testing.T) {
	old := jobsTableWidth
	jobsTableWidth = func(io.Writer) int { return 50 }
	t.Cleanup(func() { jobsTableWidth = old })
	name := "align_sample_with_a_very_long_name_that_cannot_fit_the_terminal"
	queue := func() *fakeJobScheduler {
		return &fakeJobScheduler{jobs: []model.JobInfo{{ID: model.JobID{Job: "21"}, Name: name, State: model.JobRunning, Cpus: 8, MemMB: 65536, TimeLimit: time.Hour}}}
	}

	cut, err := runJobs(t, queue())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cut, name) || !strings.Contains(cut, "…") {
		t.Errorf("the table was not cut to the terminal:\n%s", cut)
	}
	whole, err := runJobs(t, queue(), "--no-trunc")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(whole, name) || strings.Contains(whole, "…") {
		t.Errorf("--no-trunc cut a value:\n%s", whole)
	}
}

// --detail shows every job as a block, in ID order with a blank line between, and reads the full listing.
func TestJobsDetailShowsEveryJobInFull(t *testing.T) {
	f := &fakeJobScheduler{jobs: fakeQueue()}
	out, err := runJobs(t, f, "--detail")
	if err != nil {
		t.Fatal(err)
	}
	if !f.full {
		t.Error("--detail did not ask for the full listing")
	}
	var titles []string
	for _, block := range strings.Split(strings.TrimRight(out, "\n"), "\n\n") {
		titles = append(titles, strings.SplitN(block, "\n", 2)[0])
	}
	want := []string{"9  pending  Align_Index", "21  running  align_sample", "30  running  Count"}
	if !slices.Equal(titles, want) {
		t.Errorf("blocks start with %q, want %q", titles, want)
	}
	if strings.Contains(out, "JOBID") {
		t.Errorf("--detail printed a table:\n%s", out)
	}
}

func TestJobsDetailWithTasksShowsEachTask(t *testing.T) {
	out, err := runJobs(t, &fakeJobScheduler{jobs: fakeQueue()}, "--detail", "--tasks")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(strings.Split(strings.TrimRight(out, "\n"), "\n\n")); got != 5 {
		t.Errorf("%d blocks, want one for each of the 2 jobs and 3 tasks:\n%s", got, out)
	}
}

func TestJobsDetailAndJSONExclude(t *testing.T) {
	c := schedulerJobsCmd
	if err := c.ParseFlags([]string{"--detail", "--json"}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, name := range []string{"detail", "json"} {
			_ = c.Flags().Set(name, "false")
			c.Flags().Lookup(name).Changed = false
		}
	}()
	if err := c.ValidateFlagGroups(); err == nil {
		t.Error("--detail with --json was accepted")
	}
}

// A scheduler that was found but cannot list jobs is named in the document, and is not "not_found".
func TestJobsJSONNamesASchedulerThatCannotList(t *testing.T) {
	clearJobEnv(t)
	out, err := runJobs(t, statusScheduler{}, "--json")
	if err == nil {
		t.Fatal("a scheduler that cannot list jobs did not fail")
	}
	var doc struct {
		Scheduler struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"scheduler"`
		Problems []struct{} `json:"problems"`
	}
	if jerr := json.Unmarshal([]byte(out), &doc); jerr != nil {
		t.Fatalf("%v\n%s", jerr, out)
	}
	if doc.Scheduler.Type != "fake" || doc.Scheduler.Status != "available" || len(doc.Problems) != 1 {
		t.Errorf("document = %+v, want the fake scheduler as available and the problem", doc)
	}
}

// With no scheduler found the document still has one, and its status says so.
func TestJobsJSONWithNoSchedulerSaysNotFound(t *testing.T) {
	schedulerJobsJSON = true
	t.Cleanup(func() { schedulerJobsJSON = false })
	c := schedulerJobsCmd
	var out bytes.Buffer
	c.SetOut(&out)
	if err := jobsFailure(c, nil, errors.New("no scheduler")); err == nil {
		t.Fatal("the failure was not returned")
	}
	var doc struct {
		Scheduler map[string]any `json:"scheduler"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if len(doc.Scheduler) != 1 || doc.Scheduler["status"] != "not_found" {
		t.Errorf("scheduler = %v, want only the status not_found", doc.Scheduler)
	}
}

func jsonJobs(t *testing.T, out string) []map[string]any {
	t.Helper()
	var doc struct {
		SchemaVersion int              `json:"schema_version"`
		Scheduler     map[string]any   `json:"scheduler"`
		Jobs          []map[string]any `json:"jobs"`
		Problems      []map[string]any `json:"problems"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if doc.SchemaVersion != 1 || doc.Scheduler["type"] != "fake" || len(doc.Problems) != 0 {
		t.Errorf("document header = %+v", doc)
	}
	return doc.Jobs
}

func TestJobsJSONRecords(t *testing.T) {
	submit := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	queue := fakeQueue()
	queue[0].SubmitTime, queue[0].StartTime = submit, submit.Add(90*time.Second)
	queue[0].Elapsed = 2 * time.Hour
	queue[0].Gpus = []model.JobGpu{{Type: "h100", Count: 1}}
	queue[0].Stdout, queue[0].Stderr = "/s/a.out", "/s/a.out"

	out, err := runJobs(t, &fakeJobScheduler{jobs: queue}, "--json")
	if err != nil {
		t.Fatal(err)
	}
	jobs := jsonJobs(t, out)
	if len(jobs) != 3 {
		t.Fatalf("%d records, want 9, 21 and the array", len(jobs))
	}

	running := jobs[1]
	if running["id"] != "21" || running["state"] != "running" || running["source"] != "queue" {
		t.Errorf("running = %v", running)
	}
	if running["elapsed_s"] != float64(7200) || running["queued_s"] != float64(90) || running["time_limit_s"] != float64(43200) {
		t.Errorf("seconds = %v", running)
	}
	if running["submit_time"] != "2026-11-12T10:00:00Z" || running["start_time"] != "2026-11-12T10:01:30Z" {
		t.Errorf("times = %v", running)
	}
	if res := running["resources"].(map[string]any); res["cpus"] != float64(8) || res["mem_mb"] != float64(65536) {
		t.Errorf("resources = %v", res)
	}
	if running["stdout"] != "/s/a.out" || running["stderr"] != "/s/a.out" {
		t.Errorf("logs = %v", running)
	}

	pending := jobs[0]
	for _, key := range []string{"start_time", "end_time", "elapsed_s", "queued_s", "node_list"} {
		if _, ok := pending[key]; ok {
			t.Errorf("pending job has %q, want it left out", key)
		}
	}
	if pending["reason"] != "Priority" {
		t.Errorf("pending = %v", pending)
	}

	array := jobs[2]
	tasks := array["tasks"].(map[string]any)
	if array["id"] != "30" || tasks["running"] != float64(1) || tasks["pending"] != float64(2) {
		t.Errorf("array = %v", array)
	}
	if ids := tasks["pending_ids"].([]any); len(ids) != 2 || ids[0] != "30_2" {
		t.Errorf("pending ids = %v", ids)
	}
	for _, key := range []string{"elapsed_s", "start_time", "end_time", "array_id", "task_id"} {
		if _, ok := array[key]; ok {
			t.Errorf("array has %q, want it left out", key)
		}
	}
}

func TestJobsJSONTasksCarryTheirArray(t *testing.T) {
	out, err := runJobs(t, &fakeJobScheduler{jobs: fakeQueue()}, "--json", "--tasks")
	if err != nil {
		t.Fatal(err)
	}
	jobs := jsonJobs(t, out)
	if len(jobs) != 5 {
		t.Fatalf("%d records, want one per task", len(jobs))
	}
	if task := jobs[3]; task["id"] != "30_2" || task["array_id"] != "30" || task["task_id"] != "2" {
		t.Errorf("task = %v", task)
	}
	if _, ok := jobs[3]["tasks"]; ok {
		t.Error("a task is not an array")
	}
}

func TestJobsJSONUnlimitedAndLists(t *testing.T) {
	q := []model.JobInfo{{ID: model.JobID{Job: "5"}, Name: "x", State: model.JobPending, TimeUnlimited: true}}
	out, _ := runJobs(t, &fakeJobScheduler{jobs: q}, "--json")
	job := jsonJobs(t, out)[0]
	if job["time_unlimited"] != true {
		t.Errorf("job = %v", job)
	}
	if _, ok := job["time_limit_s"]; ok {
		t.Error("no limit figure when there is no limit")
	}
	if p, ok := job["partitions"].([]any); !ok || len(p) != 0 {
		t.Errorf("partitions = %v, want []", job["partitions"])
	}
	if g := job["resources"].(map[string]any)["gpus"]; g == nil {
		t.Error("gpus must be [], never null")
	}
}

func TestJobsJSONEmptyQueueIsAnEmptyList(t *testing.T) {
	out, err := runJobs(t, &fakeJobScheduler{}, "--json")
	if err != nil || !strings.Contains(out, `"jobs": []`) {
		t.Errorf("out = %s, err = %v", out, err)
	}
}

func TestJobsJSONFailedListingWritesTheProblemAndFails(t *testing.T) {
	out, err := runJobs(t, &fakeJobScheduler{err: errors.New("Unable to contact slurm controller")}, "--json")
	if err == nil {
		t.Error("a failed listing must exit non-zero in JSON too")
	}
	var doc struct {
		Jobs     []any            `json:"jobs"`
		Problems []map[string]any `json:"problems"`
	}
	if jerr := json.Unmarshal([]byte(out), &doc); jerr != nil || len(doc.Problems) != 1 ||
		!strings.Contains(doc.Problems[0]["message"].(string), "Unable to contact") || len(doc.Jobs) != 0 {
		t.Errorf("document = %s (%v)", out, jerr)
	}
}

func TestJobsAskForFullFieldsOnlyForJSON(t *testing.T) {
	f := &fakeJobScheduler{}
	_, _ = runJobs(t, f)
	if f.full {
		t.Error("a table does not ask for the log paths and times")
	}
	_, _ = runJobs(t, f, "--json")
	if !f.full {
		t.Error("--json asks for the full fields")
	}
}

func TestJobsByIDLooksUpOnceAndNeverLists(t *testing.T) {
	f := &fakeJobScheduler{lookup: lookupInQueue}
	if _, err := runJobs(t, f, "9", "21", "30_2"); err != nil {
		t.Fatal(err)
	}
	if len(f.looked) != 1 || strings.Join(f.looked[0], " ") != "9 21 30_2" || f.calls != 1 {
		t.Errorf("lookups = %v, calls = %d, want one lookup of all three IDs", f.looked, f.calls)
	}
	if _, err := runJobs(t, f, "align"); err != nil || len(f.looked) != 1 {
		t.Errorf("a search term must list, not look up: %v", f.looked)
	}
}

func TestJobsOneIDShowsTheDetailAndSeveralShowTheTable(t *testing.T) {
	f := &fakeJobScheduler{lookup: lookupInQueue}
	one, _ := runJobs(t, f, "21")
	if strings.HasPrefix(one, "JOBID") || !strings.HasPrefix(one, "21  running  align_sample\n") || !strings.Contains(one, "  resources   8 cpus, 64.0 GiB") {
		t.Errorf("one ID:\n%s", one)
	}
	many, _ := runJobs(t, f, "21", "9")
	if !strings.HasPrefix(many, "JOBID") {
		t.Errorf("two IDs:\n%s", many)
	}
	tasks, _ := runJobs(t, f, "--tasks", "30")
	if !strings.HasPrefix(tasks, "JOBID") || len(rowIDs(tasks)) != 3 {
		t.Errorf("an array with --tasks is a row per task:\n%s", tasks)
	}
}

// An ID with no record is shown in that state, and makes the command fail.
func TestJobsNotFoundIsShownAndFails(t *testing.T) {
	f := &fakeJobScheduler{lookup: lookupInQueue}
	for _, arg := range []string{"--detail", "--json"} {
		if out, err := runJobs(t, f, arg, "999"); err == nil || !strings.Contains(err.Error(), "no record of 999") || !strings.Contains(out, "notfound") {
			t.Errorf("%s: out = %q, err = %v", arg, out, err)
		}
	}
	out, err := runJobs(t, f, "999", "21")
	if err == nil || !strings.Contains(out, "999") || !strings.Contains(out, "notfound") || strings.HasPrefix(out, "999") {
		t.Errorf("table:\n%s", out)
	}
}

func TestJobsJSONOfALookupHasTheFinishedFields(t *testing.T) {
	cpu := 3 * time.Hour
	code, sig := 3, 9
	f := &fakeJobScheduler{lookup: func(ids []model.JobID) []model.JobInfo {
		return []model.JobInfo{
			{ID: model.JobID{Job: "5"}, Name: "a", State: model.JobFailed, Failure: model.FailureNonzeroExit, ExitCode: &code, ExitSignal: &sig,
				CpuTime: &cpu, PeakMemMB: 2048, Source: model.SourceHistory},
			{ID: model.JobID{Job: "6"}, State: model.JobNotFound},
		}
	}}
	out, err := runJobs(t, f, "--json", "5", "6")
	if err == nil {
		t.Error("6 has no record, and the command did not fail")
	}
	jobs := jsonJobs(t, out)
	failed := jobs[0]
	if failed["failure"] != "nonzero_exit" || failed["exit_code"] != float64(3) || failed["exit_signal"] != float64(9) || failed["source"] != "history" {
		t.Errorf("failed = %v", failed)
	}
	if usage := failed["usage"].(map[string]any); usage["cpu_time_s"] != float64(10800) || usage["peak_mem_mb"] != float64(2048) {
		t.Errorf("usage = %v", failed["usage"])
	}
	missing := jobs[1]
	if missing["state"] != "notfound" {
		t.Errorf("missing = %v", missing)
	}
	for _, key := range []string{"source", "failure", "exit_code", "usage", "start_time"} {
		if _, ok := missing[key]; ok {
			t.Errorf("an unknown ID has %q", key)
		}
	}
}

func TestJobsJSONOfAnArrayLookupHasEveryTask(t *testing.T) {
	task := func(id string, state model.JobState) model.JobInfo {
		return model.JobInfo{ID: model.JobID{Job: "7", Task: "7_" + id}, ArrayIndex: id, Name: "count", State: state, Source: model.SourceHistory,
			SubmitTime: time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)}
	}
	t1, t2 := task("1", model.JobSuccess), task("2", model.JobFailed)
	t1.StartTime, t1.EndTime = t1.SubmitTime.Add(time.Minute), t1.SubmitTime.Add(10*time.Minute)
	t2.StartTime, t2.EndTime = t1.SubmitTime.Add(2*time.Minute), t1.SubmitTime.Add(20*time.Minute)
	f := &fakeJobScheduler{lookup: func([]model.JobID) []model.JobInfo {
		return []model.JobInfo{t1, t2, task("3", model.JobCancelled)}
	}}
	out, _ := runJobs(t, f, "--json", "7")
	array := jsonJobs(t, out)[0]
	tasks := array["tasks"].(map[string]any)
	if array["id"] != "7" || array["state"] != "failed" || tasks["total"] != float64(3) || tasks["success"] != float64(1) ||
		tasks["failed"] != float64(1) || tasks["cancelled"] != float64(1) {
		t.Errorf("array = %v", array)
	}
	if ids := tasks["failed_ids"].([]any); len(ids) != 1 || ids[0] != "7_2" {
		t.Errorf("failed ids = %v", ids)
	}
	if array["start_time"] != "2026-11-12T10:01:00Z" || array["end_time"] != "2026-11-12T10:20:00Z" || array["queued_s"] != float64(60) {
		t.Errorf("times = %v", array)
	}
	if _, ok := array["elapsed_s"]; ok {
		t.Error("an array has no elapsed")
	}
}

func TestJobsJSONLayoutHasRanksPerNodeOnlyWhenFixed(t *testing.T) {
	f := &fakeJobScheduler{jobs: []model.JobInfo{
		{ID: model.JobID{Job: "1"}, Name: "a", State: model.JobRunning, NodeCount: 2, Ranks: 4, RanksPerNode: 2, CpusPerRank: 2},
		{ID: model.JobID{Job: "2"}, Name: "b", State: model.JobRunning, NodeCount: 2, Ranks: 4, CpusPerRank: 2},
	}}
	out, err := runJobs(t, f, "--json")
	if err != nil {
		t.Fatal(err)
	}
	jobs := jsonJobs(t, out)
	fixed, placed := jobs[0]["resources"].(map[string]any), jobs[1]["resources"].(map[string]any)
	if fixed["ranks"] != float64(4) || fixed["ranks_per_node"] != float64(2) || fixed["cpus_per_rank"] != float64(2) {
		t.Errorf("fixed = %v", fixed)
	}
	if _, ok := placed["ranks_per_node"]; ok || placed["ranks"] != float64(4) {
		t.Errorf("placed by the scheduler = %v, want ranks and no split", placed)
	}
}

// A held and a suspended job are states of their own, alone and in the counts of an array.
func TestJobsJSONTellsHeldAndSuspendedJobs(t *testing.T) {
	task := func(id string, state model.JobState) model.JobInfo {
		return model.JobInfo{ID: model.JobID{Job: "7", Task: "7_" + id}, ArrayIndex: id, State: state, Source: model.SourceQueue}
	}
	f := &fakeJobScheduler{jobs: []model.JobInfo{
		{ID: model.JobID{Job: "5"}, State: model.JobHeld, Reason: "JobHeldUser"}, {ID: model.JobID{Job: "6"}, State: model.JobSuspended},
		task("1", model.JobSuspended), task("2", model.JobHeld), task("3", model.JobPending),
	}}
	out, err := runJobs(t, f, "--json")
	if err != nil {
		t.Fatal(err)
	}
	jobs := jsonJobs(t, out)
	if jobs[0]["state"] != "held" || jobs[0]["reason"] != "JobHeldUser" || jobs[1]["state"] != "suspended" || jobs[2]["state"] != "suspended" {
		t.Errorf("jobs = %v", jobs)
	}
	tasks := jobs[2]["tasks"].(map[string]any)
	if tasks["held"] != float64(1) || tasks["suspended"] != float64(1) || tasks["pending"] != float64(1) || tasks["running"] != float64(0) ||
		tasks["held_ids"].([]any)[0] != "7_2" || tasks["suspended_ids"].([]any)[0] != "7_1" {
		t.Errorf("tasks = %v", tasks)
	}
}
