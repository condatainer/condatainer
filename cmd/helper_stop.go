package cmd

import (
	"context"
	"errors"
	"fmt"
	"time"

	ui "github.com/condatainer/condatainer/cmd/internal/ui"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var helperStopCmd = &cobra.Command{
	Use:   "stop [flags] [name|id]",
	Short: "Stop a running helper",
	Long: `Stop a running helper.

- With no name, it asks which running helper to stop.
- With a name, it asks only when several of that helper run.
- With a run id, it stops that run.
- Exits with an error unless every chosen run was stopped.`,
	Example: `  condatainer helper stop
  condatainer helper stop code-server
  condatainer helper stop code-server-20261220-004344
  condatainer helper stop --all`,
	Args:         cobra.MaximumNArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		refuseInsideJob(cmd)
		name := ""
		if len(args) > 0 {
			name = args[0]
		}
		return runHelperStop(cmd.Context(), name, helperStopAll)
	},
	ValidArgsFunction: completeHelperScripts,
}

var helperStopAll bool

// The ways a stop ends with no helper stopped. Only a stop of every chosen run exits cleanly.
var (
	errNoRunToStop   = errors.New("no helpers running")
	errStopCancelled = errors.New("not stopped: cancelled")
	errStopFailed    = errors.New("not stopped")
)

func init() {
	helperStopCmd.Flags().BoolVarP(&helperStopAll, "all", "a", false, "Stop every match without asking")
}

// runHelperStop stops running instances of a helper. name filters to one helper
// script; empty means all. stopAll stops every match without prompting.
//
//   - name is the id of a running instance: that instance is stopped directly.
//   - name set and one instance running: it is stopped directly.
//   - name empty: the picker is always shown, as confirmation.
//   - several instances and stopAll false: the user chooses one or all via OfferStopPicker.
func runHelperStop(ctx context.Context, name string, stopAll bool) error {
	if name != "" {
		all, err := helper.RunningHelpers("")
		if err != nil {
			return err
		}
		if r := runByID(all, name); r != nil {
			return stopRuns(ctx, []*helper.HelperRun{r})
		}
	}
	running, err := helper.RunningHelpers(name)
	if err != nil {
		return err
	}
	if len(running) == 0 {
		switch {
		case name == "":
			return errNoRunToStop
		case helperInstalled(name):
			return fmt.Errorf("no %s helper running", name)
		}
		return fmt.Errorf("%s is not a helper or the id of a running one", name)
	}

	var toStop []*helper.HelperRun
	// Skip picker only when a specific name is given and there is exactly one match.
	if stopAll || (name != "" && len(running) == 1) {
		toStop = running
	} else {
		chosen, pickErr := ui.OfferStopPicker(ctx, name, running)
		if pickErr != nil {
			return pickErr
		}
		if len(chosen) == 0 {
			return errStopCancelled
		}
		toStop = chosen
	}

	return stopRuns(ctx, toStop)
}

// helperInstalled reports whether a helper script of that name is installed.
func helperInstalled(name string) bool {
	_, err := config.FindHelperScript(name)
	return err == nil
}

// runByID is the run whose id is id, or nil.
func runByID(runs []*helper.HelperRun, id string) *helper.HelperRun {
	for _, r := range runs {
		if r.ID == id {
			return r
		}
	}
	return nil
}

// stopRuns stops each run and reports the outcome of each. It returns an error when any run is still active.
func stopRuns(ctx context.Context, runs []*helper.HelperRun) error {
	failed := 0
	for _, r := range runs {
		if err := stopHelperRun(ctx, r); err != nil {
			utils.PrintWarning("Failed to stop %s: %v", r.ID, err)
			failed++
		} else {
			utils.PrintSuccess("Stopped %s", r.ID)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%w: %d of %d runs", errStopFailed, failed, len(runs))
	}
	return nil
}

// stopHelperRun stops a single helper run with helper.StopRun and marks its
// history entry "done". A helper on another host, or a scheduled job whose
// cancel did not finish, stays active and the error is returned.
func stopHelperRun(ctx context.Context, r *helper.HelperRun) error {
	if err := helper.StopRun(ctx, r); helper.StopKeepsRun(err) {
		return err
	} else if err != nil {
		utils.PrintDebug("stop %s: %v", r.ID, err) // a headless process that is already gone
	}
	return helper.UpdateHistoryStatus(r.ID, "done", time.Now())
}
