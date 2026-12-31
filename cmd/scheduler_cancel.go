package cmd

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var schedulerCancelJSON bool

// haveTerminal and confirmCancel are the terminal check and the question, so a test can answer them.
var (
	haveTerminal  = utils.IsInteractiveShell
	confirmCancel = utils.Confirm
)

var (
	errSomeNotCancelled = errors.New("some jobs were not cancelled")
	errNoneCancelled    = errors.New("no job was cancelled")
)

var schedulerCancelCmd = &cobra.Command{
	SilenceUsage: true, // Runtime errors should not show usage
	Use:          "cancel [flags] <id>...|<term>...",
	Args:         cobra.MinimumNArgs(1),
	Short:        "Cancel your jobs by ID or by search term",
	Long: `Cancel your waiting and running jobs, by ID or by search term.

Give IDs or search terms, not both:
- An ID is a job or one task of a job array, as your scheduler prints it.
- Quote an ID that has brackets, such as '4023[4]'.
- The ID of a job array cancels all of its tasks.
- Search terms match the job name. You see the jobs and are asked first.

` + searchSyntaxHint,
	Example: `  condatainer scheduler cancel 245068 245070
  condatainer scheduler cancel 245080_4       # One task of a job array
  condatainer scheduler cancel align          # Asks first
  condatainer scheduler cancel 245068 --host  # From inside a container`,
	RunE: runSchedulerCancel,
}

// cancelPick is a job the command picked, and what happened to it. Key is the ID passed to the scheduler.
type cancelPick struct {
	job     model.JobInfo
	key     model.JobID
	outcome model.CancelOutcome
	message string
}

func runSchedulerCancel(cmd *cobra.Command, args []string) error {
	if done, err := runOnHostIfAsked(cmd, args); done {
		return err
	}
	sched, lister, err := lookupJobLister("cancelling jobs")
	if err != nil {
		return cancelFailure(cmd, sched, err)
	}
	ids, terms, err := splitJobArgs(args, sched.Kind().ParseID)
	if err != nil {
		return err
	}

	listed, err := lister.ListJobs(cmd.Context(), model.ListOptions{Full: schedulerCancelJSON})
	if err != nil {
		return cancelFailure(cmd, sched, err)
	}
	ids = model.ResolveIDs(ids, listed)
	picks, send := pickToCancel(listed, ids, terms)
	if len(picks) == 0 {
		return cancelFailure(cmd, sched, errors.New(noJobs(terms)))
	}

	out := cmd.OutOrStdout()
	asks := len(terms) > 0 && !utils.ShouldAnswerYes()
	if !schedulerCancelJSON {
		jobs := make([]model.JobInfo, 0, len(picks))
		for _, p := range picks {
			if p.outcome != model.CancelNotFound {
				jobs = append(jobs, p.job)
			}
		}
		if len(jobs) > 0 {
			scheduler.WriteJobTable(out, jobs, writerWidth(out))
		}
	}
	if asks {
		switch {
		case schedulerCancelJSON:
			return writeCancelDoc(cmd, sched, picks, false, nil)
		case !haveTerminal():
			return fmt.Errorf("`condatainer scheduler cancel` asks first when a search term picks the jobs, and there is no terminal here; run it in a terminal or pass `-y`")
		case !confirmCancel(cmd.Context(), out, cancelQuestion(len(picks))):
			return nil
		}
	}

	var results []model.CancelResult
	var callErr error
	if len(send) > 0 {
		results, callErr = sched.Cancel(cmd.Context(), send)
	}
	if callErr != nil {
		results = make([]model.CancelResult, len(send))
		for i, id := range send {
			results[i] = model.CancelResult{ID: id, Outcome: model.CancelError, Message: callErr.Error()}
		}
	}
	for i := range picks {
		for _, r := range results {
			if r.ID == picks[i].key {
				picks[i].outcome, picks[i].message = r.Outcome, r.Message
			}
		}
	}

	if schedulerCancelJSON {
		if werr := writeCancelDoc(cmd, sched, picks, true, callErr); werr != nil {
			return werr
		}
	} else {
		printCancelSummary(out, picks)
	}
	if callErr != nil {
		return callErr
	}
	sent := 0
	for _, p := range picks {
		if p.outcome == model.CancelSent {
			sent++
		}
	}
	switch sent {
	case len(picks):
		return nil
	case 0:
		return errNoneCancelled
	}
	return errSomeNotCancelled
}

// pickToCancel chooses what to cancel from the user's listed jobs, and the IDs to pass to the scheduler.
//   - Named IDs: an ID that is in the listing is sent as the user wrote it, and one that is not is not found
//     and never sent.
//   - Search terms: the jobs whose names match, an array as one job.
func pickToCancel(listed []model.JobInfo, ids []model.JobID, terms []string) (picks []cancelPick, send []model.JobID) {
	chosen := foldArrays(selectJobs(listed, ids, terms), ids, false)
	model.SortJobs(chosen)
	if len(ids) == 0 {
		for _, j := range chosen {
			picks = append(picks, cancelPick{job: j, key: j.ID})
			send = append(send, j.ID)
		}
		return picks, send
	}

	for _, id := range slices.Compact(slices.SortedFunc(slices.Values(ids), model.CompareJobIDs)) {
		if id.IsTask() && slices.Contains(ids, id.Whole()) {
			continue // cancelling the array cancels its task
		}
		if !slices.ContainsFunc(listed, func(j model.JobInfo) bool { return id.Covers(j.ID) }) {
			picks = append(picks, cancelPick{job: model.JobInfo{ID: id, State: model.JobNotFound}, key: id, outcome: model.CancelNotFound})
			continue
		}
		send = append(send, id)
	}
	for _, j := range chosen {
		key := j.ID
		if !slices.Contains(ids, key) {
			key = j.ID.Whole()
		}
		picks = append(picks, cancelPick{job: j, key: key})
	}
	slices.SortStableFunc(picks, func(a, b cancelPick) int { return model.CompareJobIDs(a.job.ID, b.job.ID) })
	return picks, send
}

func cancelQuestion(n int) string {
	if n == 1 {
		return "Cancel this job? [y/N]: "
	}
	return fmt.Sprintf("Cancel these %d jobs? [y/N]: ", n)
}

// printCancelSummary reports what the scheduler refused, then the IDs sent and the IDs not found.
func printCancelSummary(w io.Writer, picks []cancelPick) {
	var sent, missing []string
	for _, p := range picks {
		switch p.outcome {
		case model.CancelSent:
			sent = append(sent, p.key.String())
		case model.CancelNotFound:
			missing = append(missing, p.key.String())
		case model.CancelError:
			utils.PrintError("%s: %s", p.key, p.message)
		}
	}
	if len(sent) > 0 {
		fmt.Fprintln(w, "Cancelled: "+strings.Join(sent, ", "))
	}
	if len(missing) > 0 {
		fmt.Fprintln(w, "Not found: "+strings.Join(missing, ", "))
	}
}

// writeCancelDoc writes the document of a cancel. acted is false for a preview, which has no outcome.
func writeCancelDoc(cmd *cobra.Command, sched model.Client, picks []cancelPick, acted bool, callErr error) error {
	doc := &report.Cancel{Scheduler: schedulerRecord(sched, ""), Jobs: report.List[report.CancelJob]{}, Problems: report.List[report.Problem]{}}
	if callErr != nil {
		doc.Problems = append(doc.Problems, report.Problem{Message: callErr.Error()})
	}
	for _, p := range picks {
		rec := report.CancelJob{Job: jobRecord(p.job)}
		if acted || p.outcome == model.CancelNotFound {
			rec.Cancel, rec.Error = string(p.outcome), p.message
		}
		doc.Jobs = append(doc.Jobs, rec)
	}
	return report.Write(cmd.OutOrStdout(), doc)
}

// cancelFailure reports a call that could not pick the jobs. A nil sched is none found.
func cancelFailure(cmd *cobra.Command, sched model.Client, err error) error {
	return writeFailure(schedulerCancelJSON, err, func() error {
		return report.Write(cmd.OutOrStdout(), &report.Cancel{Scheduler: schedulerRecord(sched, ""), Jobs: report.List[report.CancelJob]{}, Problems: problemList([]string{err.Error()})})
	})
}

func init() {
	jsonFlag(schedulerCancelCmd.Flags(), &schedulerCancelJSON)
	addHostFlags(schedulerCancelCmd.Flags())
}
