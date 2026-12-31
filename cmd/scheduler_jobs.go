package cmd

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var (
	schedulerJobsTasks   bool
	schedulerJobsDetail  bool
	schedulerJobsNoTrunc bool
	schedulerJobsJSON    bool
)

// jobsTableWidth is the width the jobs table fits. Tests replace it.
var jobsTableWidth = writerWidth

var schedulerJobsCmd = &cobra.Command{
	SilenceUsage: true, // Runtime errors should not show usage
	Use:          "jobs [flags] [<id>...|<term>...]",
	Short:        "List your jobs, or look jobs up by ID",
	Long: `List your waiting and running jobs, or look up jobs by ID.

Give IDs or search terms, not both:
- An ID is a job or one task of a job array, as your scheduler prints it.
- Quote an ID that has brackets, such as '4023[4]'.
- IDs also find jobs that ended. One ID shows that job in full.
- Search terms match the names of your waiting and running jobs.

Columns:
- CPUS, GPUS and MEM are what the job asked for, or holds once it runs.
- TIME is the limit, used/limit while it runs, or the time it took.
- NOTE is why a job waits or failed.
- NOTE counts the tasks of a job array, which is one row.
- NOTE shows 2n x 4r x 2c for 2 nodes, 4 ranks on each and 2 CPUs per rank.

In a cell:
- A - is not reported. In TIME, inf is no limit.
- The state held means that you or an admin has to release the job.
- The state notfound means that the scheduler has no record of the ID.

` + searchSyntaxHint,
	Example: `  condatainer scheduler jobs
  condatainer scheduler jobs align          # Jobs with "align" in the name
  condatainer scheduler jobs 'align_*'      # Wildcard
  condatainer scheduler jobs 245068         # One job in full, even if ended
  condatainer scheduler jobs 245068 245070  # Several jobs as rows
  condatainer scheduler jobs --tasks 245080
  condatainer scheduler jobs --host         # From inside a container`,
	RunE: runSchedulerJobs,
}

// lookupJobLister finds the scheduler that lists jobs, for a command that is doing something. A scheduler that
// was found but cannot list is returned with the error, and none found is nil.
func lookupJobLister(doing string) (model.Client, model.JobLister, error) {
	sched, err := lookupQueryScheduler()
	if err != nil {
		return nil, nil, err
	}
	lister, ok := sched.(model.JobLister)
	if !ok {
		return sched, nil, fmt.Errorf("%s is not supported on %s", doing, sched.Kind().Type)
	}
	return sched, lister, nil
}

var errMixedJobArgs = errors.New("give job IDs or search terms, not both")

// splitJobArgs sorts the arguments into job IDs and search terms. Giving both is an error.
func splitJobArgs(args []string, parseID func(string) (model.JobID, bool)) (ids []model.JobID, terms []string, err error) {
	for _, a := range args {
		if id, ok := parseID(a); ok {
			ids = append(ids, id)
		} else {
			terms = append(terms, a)
		}
	}
	if len(ids) > 0 && len(terms) > 0 {
		return nil, nil, errMixedJobArgs
	}
	return ids, terms, nil
}

// selectJobs keeps the jobs the arguments name, before arrays are folded.
//   - An ID selects the job, and the tasks of an array of that ID.
//   - Search terms match the job name as they match an overlay's, but an exact name does not hide the longer ones.
func selectJobs(jobs []model.JobInfo, ids []model.JobID, terms []string) []model.JobInfo {
	if len(ids) == 0 && len(terms) == 0 {
		return jobs
	}
	lower := make([]string, len(terms))
	for i, t := range terms {
		lower[i] = strings.ToLower(t)
	}
	query := NewSearchQuery(lower, nil)
	var kept []model.JobInfo
	for _, j := range jobs {
		var match bool
		if len(ids) > 0 {
			match = slices.ContainsFunc(ids, func(id model.JobID) bool { return id.Covers(j.ID) })
		} else {
			match = query.Matches(j.Name)
		}
		if match {
			kept = append(kept, j)
		}
	}
	return kept
}

// foldArrays folds the tasks of each array into one row, except the tasks an ID named on its own.
// complete says the tasks are every task of the array, as a lookup by ID gives.
func foldArrays(jobs []model.JobInfo, ids []model.JobID, complete bool) []model.JobInfo {
	var alone, rest []model.JobInfo
	for _, j := range jobs {
		if j.IsTask() && slices.Contains(ids, j.ID) && !slices.Contains(ids, j.ID.Whole()) {
			alone = append(alone, j)
		} else {
			rest = append(rest, j)
		}
	}
	return append(model.GroupArrayTasks(rest, complete), alone...)
}

// jobRecord describes a job for the JSON document.
func jobRecord(j model.JobInfo) report.Job {
	rec := report.Job{
		ID: j.ID.String(), State: string(j.State), Name: j.Name,
		Partitions: report.List[string](j.Partitions), Reason: j.Reason,
		NodeList: report.List[string](j.NodeList), TimeUnlimited: j.TimeUnlimited,
		TimeLimitS: int64(j.TimeLimit.Seconds()),
		Stdout:     j.Stdout, Stderr: j.Stderr, Source: j.Source,
		Resources: report.JobResources{
			Cpus: j.Cpus, MemMB: j.MemMB, Nodes: j.NodeCount, Gpus: report.List[report.JobGpu]{},
			Ranks: j.Ranks, CpusPerRank: j.CpusPerRank, RanksPerNode: j.RanksPerNode,
		},
	}
	if j.IsTask() {
		rec.ArrayID, rec.TaskID = j.ID.Job, j.ArrayIndex
	}
	for _, g := range j.Gpus {
		rec.Resources.Gpus = append(rec.Resources.Gpus, report.JobGpu{Type: g.Type, Count: g.Count})
	}
	for _, d := range j.DependsOn {
		rec.DependsOn = append(rec.DependsOn, report.JobDependency{Type: d.Type, JobID: d.JobID, Satisfied: d.Satisfied, Failed: d.Failed})
	}
	rfc := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.Format(time.RFC3339)
	}
	rec.SubmitTime = rfc(j.SubmitTime)

	rec.StartTime, rec.EndTime = rfc(j.StartTime), rfc(j.EndTime)
	if !j.StartTime.IsZero() && !j.SubmitTime.IsZero() {
		queued := int64(j.StartTime.Sub(j.SubmitTime).Seconds())
		rec.QueuedS = &queued
	}
	if j.IsArray() {
		rec.Tasks = arrayTasksRecord(j)
		return rec
	}
	if !j.StartTime.IsZero() {
		elapsed := int64(j.Elapsed.Seconds())
		rec.ElapsedS = &elapsed
	}

	rec.Failure = j.Failure
	rec.ExitCode, rec.ExitSignal = j.ExitCode, j.ExitSignal
	if j.CpuTime != nil || j.PeakMemMB > 0 {
		rec.Usage = &report.JobUsage{PeakMemMB: j.PeakMemMB}
		if j.CpuTime != nil {
			cpu := int64(j.CpuTime.Seconds())
			rec.Usage.CpuTimeS = &cpu
		}
	}
	return rec
}

// idList is the IDs as the JSON lists them.
func idList(ids []model.JobID) report.List[string] {
	var list report.List[string]
	for _, id := range ids {
		list = append(list, id.String())
	}
	return list
}

// arrayTasksRecord is the tasks of an array. A record read from the queue lists only the tasks that wait or run.
func arrayTasksRecord(j model.JobInfo) *report.JobTasks {
	t := j.Tasks
	rec := &report.JobTasks{
		Running: len(t.Running), Suspended: len(t.Suspended), Pending: len(t.Pending), Held: len(t.Held),
		RunningIDs: idList(t.Running), SuspendedIDs: idList(t.Suspended), PendingIDs: idList(t.Pending), HeldIDs: idList(t.Held),
	}
	if j.Source != model.SourceHistory {
		return rec
	}
	total, success, failed, cancelled := t.Total(), len(t.Success), len(t.Failed), len(t.Cancelled)
	rec.Total, rec.Success, rec.Failed, rec.Cancelled = &total, &success, &failed, &cancelled
	rec.SuccessIDs, rec.FailedIDs = idList(t.Success), idList(t.Failed)
	rec.CancelledIDs, rec.UnknownIDs = idList(t.Cancelled), idList(t.Other)
	return rec
}

func runSchedulerJobs(cmd *cobra.Command, args []string) error {
	if done, err := runOnHostIfAsked(cmd, args); done {
		return err
	}
	sched, lister, err := lookupJobLister("listing jobs")
	if err != nil {
		return jobsFailure(cmd, sched, err)
	}
	ids, terms, err := splitJobArgs(args, sched.Kind().ParseID)
	if err != nil {
		return err
	}

	var jobs []model.JobInfo
	if len(ids) > 0 {
		jobs, err = lister.LookupJobs(cmd.Context(), ids)
	} else {
		jobs, err = lister.ListJobs(cmd.Context(), model.ListOptions{Full: schedulerJobsJSON || schedulerJobsDetail})
		jobs = selectJobs(jobs, nil, terms)
	}
	if err != nil {
		return jobsFailure(cmd, sched, err)
	}
	ids = model.ResolveIDs(ids, jobs)
	if !schedulerJobsTasks {
		jobs = foldArrays(jobs, ids, len(ids) > 0)
	}
	model.SortJobs(jobs)

	out := cmd.OutOrStdout()
	switch {
	case schedulerJobsJSON:
		doc := &report.Jobs{Scheduler: schedulerRecord(sched, ""), Jobs: report.List[report.Job]{}, Problems: report.List[report.Problem]{}}
		for _, j := range jobs {
			doc.Jobs = append(doc.Jobs, jobRecord(j))
		}
		if err := report.Write(out, doc); err != nil {
			return err
		}
	case len(jobs) == 0:
		utils.PrintMessage("%s", noJobs(terms))
	case schedulerJobsDetail || (len(ids) == 1 && len(jobs) == 1):
		for i, j := range jobs {
			if i > 0 {
				fmt.Fprintln(out)
			}
			scheduler.WriteJobDetail(out, j)
		}
	default:
		width := jobsTableWidth(out)
		if schedulerJobsNoTrunc {
			width = 0
		}
		scheduler.WriteJobTable(out, jobs, width)
	}
	return missingJobs(jobs)
}

// noJobs says that the queue holds none of the user's jobs, or none that the terms match.
func noJobs(terms []string) string {
	if len(terms) == 0 {
		return "You have no waiting or running jobs"
	}
	quoted := make([]string, len(terms))
	for i, t := range terms {
		quoted[i] = strconv.Quote(t)
	}
	return "None of your waiting or running jobs match " + strings.Join(quoted, " and ")
}

// missingJobs is an error that names the IDs the scheduler has no record of, or nil.
func missingJobs(jobs []model.JobInfo) error {
	var ids []string
	for _, j := range jobs {
		if j.State == model.JobNotFound {
			ids = append(ids, j.ID.String())
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return fmt.Errorf("the scheduler has no record of %s", strings.Join(ids, ", "))
}

// jobsFailure reports a call that could not list jobs. A nil sched is none found.
func jobsFailure(cmd *cobra.Command, sched model.Client, err error) error {
	return writeFailure(schedulerJobsJSON, err, func() error {
		return report.Write(cmd.OutOrStdout(), &report.Jobs{Scheduler: schedulerRecord(sched, ""), Jobs: report.List[report.Job]{}, Problems: problemList([]string{err.Error()})})
	})
}

func init() {
	schedulerJobsCmd.Flags().BoolVar(&schedulerJobsTasks, "tasks", false, "Show each task of a job array as its own row")
	schedulerJobsCmd.Flags().BoolVar(&schedulerJobsDetail, "detail", false, "Show each job in full")
	schedulerJobsCmd.Flags().BoolVar(&schedulerJobsNoTrunc, "no-trunc", false, "Do not cut long values to fit the terminal")
	jsonFlag(schedulerJobsCmd.Flags(), &schedulerJobsJSON)
	schedulerJobsCmd.MarkFlagsMutuallyExclusive("detail", "json")
	addHostFlags(schedulerJobsCmd.Flags())
}
