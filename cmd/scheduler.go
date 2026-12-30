package cmd

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/runtime/hostrun"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

var (
	schedulerInfoJSON       bool
	schedulerPartitionsJSON bool
	schedulerHost           bool
	schedulerHostOn         string
)

var schedulerCmd = &cobra.Command{
	Use:   "scheduler",
	Short: "Show the job scheduler, its partitions and your jobs",
	Long:  "Show the job scheduler of this system, and your jobs on it.",
}

var errHostOnNeedsHost = errors.New("--host-on picks the node the command runs on, so it needs --host inside a container")

func init() {
	rootCmd.AddCommand(schedulerCmd)
	schedulerCmd.AddCommand(schedulerInfoCmd, schedulerPartitionsCmd, schedulerJobsCmd, schedulerCancelCmd)
}

// addHostFlags adds --host and --host-on to a member of the group.
func addHostFlags(fs *pflag.FlagSet) {
	fs.BoolVar(&schedulerHost, "host", false, "Inside a container, ask the host's scheduler")
	fs.StringVar(&schedulerHostOn, "host-on", "", "Node to run on: localhost, login or a node name (default: host_run.on)")
}

// runOnHostIfAsked sends the command to the host when --host is given inside a container. done reports that
// the host ran it, so the caller returns.
//   - The host runs the same command with the same flags, except --host and --host-on.
//   - --host on the host changes nothing. --host-on without --host inside a container is refused.
func runOnHostIfAsked(cmd *cobra.Command, args []string) (done bool, err error) {
	switch {
	case schedulerHost && runInsideContainer():
		argv := append([]string{"condatainer", "scheduler", cmd.Name()}, flagArgv(cmd.Flags(), map[string]bool{"host": true, "host-on": true})...)
		if len(args) > 0 {
			argv = append(append(argv, "--"), args...)
		}
		return true, runOnHost(cmd.Context(), argv, schedulerHostOn, "--host")
	case schedulerHostOn != "":
		return true, errHostOnNeedsHost
	}
	return false, nil
}

// hasHostRelay reports whether this is a container with a relay to the host, so --host can work.
func hasHostRelay() bool {
	return runInsideContainer() && os.Getenv(hostrun.EnvSock) != ""
}

// noScheduler is why no scheduler can be asked. A container with a relay to the host is told to add --host.
func noScheduler(err error) error {
	if hasHostRelay() {
		return fmt.Errorf("%w; add --host to ask the host", err)
	}
	return err
}

// lookupQueryScheduler finds the scheduler for a command that only reads. It also works inside a scheduled
// job, since reading state submits nothing.
func lookupQueryScheduler() (model.Client, error) {
	if sched := scheduler.ActiveScheduler(); sched != nil {
		return sched, nil
	}
	sched, err := scheduler.Find()
	if err != nil {
		return nil, noScheduler(err)
	}
	return sched, nil
}

// schedulerStatus is what can be done with a scheduler that was found.
func schedulerStatus() report.SchedulerStatus {
	if errors.Is(scheduler.CanSubmit(), model.ErrSubmitOff) {
		return report.SchedulerSubmitOff
	}
	if jobenv.IsInsideJob() {
		return report.SchedulerInsideJob
	}
	return report.SchedulerAvailable
}

// schedulerRecord describes the scheduler for the JSON documents. A nil sched is no scheduler found.
// The version is a call of its own, so a document that does not read it passes "".
func schedulerRecord(sched model.Client, version string) *report.Scheduler {
	if sched == nil {
		return &report.Scheduler{Status: report.SchedulerNotFound}
	}
	return &report.Scheduler{
		Type:    strings.ToLower(string(sched.Kind().Type)),
		Binary:  sched.Bin(),
		Version: version,
		Status:  schedulerStatus(),
	}
}

// writeFailure ends a command that could not ask the scheduler, with err. With --json, write puts out the document first.
func writeFailure(asJSON bool, err error, write func() error) error {
	if asJSON {
		if werr := write(); werr != nil {
			return werr
		}
	}
	return err
}
