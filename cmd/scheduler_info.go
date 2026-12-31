package cmd

import (
	"fmt"
	"strings"

	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var schedulerInfoCmd = &cobra.Command{
	SilenceUsage: true, // Runtime errors should not show usage
	Use:          "info",
	Args:         cobra.NoArgs,
	Short:        "Show the job scheduler of this system",
	Long: `Show the job scheduler that CondaTainer submits jobs to.

It is the one set in scheduler.type or scheduler.bin, or the first one found
on PATH.

- Status is whether a job can be submitted from here.
- Supports is what else CondaTainer can do with this type of scheduler.
- dependencies is a job that waits for another, as with run --afterok.
- mpi is a script that runs as several ranks, as with #NRANK:.`,
	Example: `  condatainer scheduler info
  condatainer scheduler info --host  # From inside a container`,
	RunE: runSchedulerInfo,
}

func init() {
	jsonFlag(schedulerInfoCmd.Flags(), &schedulerInfoJSON)
	addHostFlags(schedulerInfoCmd.Flags())
}

func runSchedulerInfo(cmd *cobra.Command, args []string) error {
	if done, err := runOnHostIfAsked(cmd, args); done {
		return err
	}
	sched, err := lookupQueryScheduler()

	if schedulerInfoJSON {
		doc := &report.SchedulerInfo{Scheduler: schedulerRecord(nil, ""), Supports: report.List[string]{}, Problems: report.List[report.Problem]{}}
		if err != nil {
			doc.Problems = problemList([]string{err.Error()})
		} else {
			doc.Scheduler = schedulerRecord(sched, sched.Version(cmd.Context()))
			doc.Supports, _ = scheduler.Features(sched)
		}
		return report.Write(cmd.OutOrStdout(), doc)
	}

	// Structured output has no [CNT] prefix.
	out := cmd.OutOrStdout()
	fmt.Fprintln(out, "Scheduler Information:")
	if err != nil {
		reason := ""
		if err != model.ErrSchedulerNotFound { // a bare one says no more than "Not found"
			reason = " (" + err.Error() + ")"
		}
		fmt.Fprintf(out, "  Status:         %s%s\n", utils.StyleError("Not found"), reason)
		return nil
	}
	source := "found on PATH"
	if scheduler.Configured() {
		source = "scheduler.bin"
	}
	fmt.Fprintf(out, "  Type:           %s\n", sched.Kind().Type)
	fmt.Fprintf(out, "  Binary:         %s (%s)\n", sched.Bin(), source)
	if version := sched.Version(cmd.Context()); version != "" {
		fmt.Fprintf(out, "  Version:        %s\n", version)
	}
	fmt.Fprintf(out, "  Status:         %s\n", schedulerStatusText(schedulerStatus()))
	supported, missing := scheduler.Features(sched)
	fmt.Fprintf(out, "  Supports:       %s\n", strings.Join(supported, ", "))
	if len(missing) > 0 {
		fmt.Fprintf(out, "  Not supported:  %s\n", strings.Join(missing, ", "))
	}
	return nil
}

// schedulerStatusText says in words what can be done with a scheduler that was found.
func schedulerStatusText(status report.SchedulerStatus) string {
	switch status {
	case report.SchedulerSubmitOff:
		return utils.StyleWarning("Submission is off") + " (scheduler.submit_job)"
	case report.SchedulerInsideJob:
		return utils.StyleWarning("Inside a job") + " (only `run --submit` submits from here)"
	}
	return utils.StyleSuccess("Available")
}
