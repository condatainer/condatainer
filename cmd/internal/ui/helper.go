package ui

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/server"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// MonitorHelper polls NFS state files until the service is ready or the job finishes.
// Ctrl+C detaches and leaves the job running.
func MonitorHelper(ctx context.Context, id string) error {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sig)
	utils.PrintMessage("Waiting for service to start...")
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	var msgOffset int64
	var stopped *helper.DoneState // a done event whose job may run again
	var asked time.Time           // when the scheduler was last asked about it

	for {
		select {
		case <-sig:
			utils.PrintMessage("Detached; the helper is still running.")
			return nil

		case <-ctx.Done():
			return nil

		case <-ticker.C:
			r := helper.PollOnce(id, msgOffset)
			msgOffset = r.NewOffset

			if r.Start != nil {
				stopped = nil
				_ = helper.UpdateHistoryRun(id, func(run *helper.HelperRun) { run.ApplyStart(r.Start) })
			}

			for _, m := range r.NewMessages {
				switch m.Level {
				case "warn":
					utils.PrintWarning("%s", m.Text)
				case "error":
					utils.PrintError("%s", m.Text)
				default:
					utils.PrintMessage("%s", m.Text)
				}
			}

			if r.Ready != nil {
				rs := r.Ready
				tmp := &helper.HelperRun{ID: id, Port: rs.Port, URLPath: rs.URLPath, ExternalURL: rs.ExternalURL}
				// The link follows the mode the run was submitted with.
				_ = helper.UpdateHistoryRun(id, func(run *helper.HelperRun) {
					run.ApplyReady(rs)
					tmp.URLMode, tmp.Runner, tmp.JobID = run.URLMode, run.Runner, run.JobID
				})
				if u := tmp.AccessURL(config.GetRunningServerPort()); u != "" {
					utils.PrintSuccess("Helper %s is ready. Access at:", id)
					utils.PrintLink(server.TokenLink(u))
				}
				if n := helper.Notification(); n == "terminal" || n == "both" {
					fmt.Print("\a")
					time.Sleep(1100 * time.Millisecond)
					fmt.Print("\a")
				}
				return nil
			}

			if r.Done != nil && r.Done.Stopped {
				stopped, r.Done = r.Done, nil
			}
			if stopped != nil && time.Since(asked) >= 10*time.Second {
				asked = time.Now()
				run := helper.HistoryEntryForID(id)
				switch {
				case run == nil || helper.JobOver(ctx, run):
					r.Done = stopped
				case run.Status == "pending":
					stopped = nil
					utils.PrintMessage("The job is in the queue again.")
				}
			}

			if r.Done != nil {
				status := helper.EndStatus(r.Done.ExitCode)
				if status == "failed" {
					utils.PrintError("Helper %s failed (exit %d). Log: %s",
						id, r.Done.ExitCode, helper.JobLogFilePath(id))
				}
				_ = helper.UpdateHistoryStatus(id, status, r.Done.Ts)
				if status == "failed" {
					return fmt.Errorf("helper %s exited with non-zero code", id)
				}
				utils.PrintMessage("Helper %s finished.", id)
				return nil
			}
		}
	}
}

// FormatAge formats an elapsed duration as a compact human-readable string
// (e.g. "6h11m", "2d3h", "45m", "<1m") suitable for "... %s ago" displays.
func FormatAge(d time.Duration) string {
	d = d.Round(time.Minute)
	if d < time.Minute {
		return "<1m"
	}
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	mins := int(d.Minutes()) % 60
	switch {
	case days > 0 && hours > 0:
		return fmt.Sprintf("%dd%dh", days, hours)
	case days > 0:
		return fmt.Sprintf("%dd", days)
	case hours > 0 && mins > 0:
		return fmt.Sprintf("%dh%dm", hours, mins)
	case hours > 0:
		return fmt.Sprintf("%dh", hours)
	default:
		return fmt.Sprintf("%dm", mins)
	}
}

// RunStatusTag returns the bracketed status tag of an active run: "[PENDING]", "[STARTING]" or "[RUNNING]".
func RunStatusTag(r *helper.HelperRun) string {
	switch r.Status {
	case "pending":
		return "[PENDING]"
	case "starting":
		return "[STARTING]"
	default:
		return "[RUNNING]"
	}
}

// FormatRunResources returns a compact resource summary like "4c/16GB/12h/a100:1".
func FormatRunResources(r *helper.HelperRun) string { return formatRunResources(r) }

func formatRunResources(r *helper.HelperRun) string {
	var parts []string
	if r.CPU > 0 {
		parts = append(parts, fmt.Sprintf("%dc", r.CPU))
	}
	if r.Mem != "" {
		parts = append(parts, r.Mem)
	}
	if r.WalltimeSecs > 0 {
		parts = append(parts, units.FormatDuration(r.Walltime()))
	}
	if r.GPU != "" {
		parts = append(parts, r.GPU)
	}
	return strings.Join(parts, "/")
}

// numberChoices writes the numbers 1 to n for a prompt: "1", "1/2" or "1-6".
func numberChoices(n int) string {
	switch n {
	case 1:
		return "1"
	case 2:
		return "1/2"
	}
	return fmt.Sprintf("1-%d", n)
}

// OfferStopPicker prompts the user to choose which running instance(s) to stop.
//   - When name is empty, lists all running helpers with their names shown.
//   - Returns the runs to stop: one entry when the user picks a number, all when "a" is entered.
//   - Returns nil slice (no error) when the user cancels with an invalid input.
func OfferStopPicker(ctx context.Context, name string, running []*helper.HelperRun) ([]*helper.HelperRun, error) {
	if name == "" {
		fmt.Println("Running helpers:")
	} else {
		fmt.Printf("Multiple %s instances running:\n", name)
	}
	for i, r := range running {
		age := FormatAge(time.Since(r.StartedAt))
		cwd := r.CWD
		if cwd == "" {
			cwd = "(no cwd)"
		}
		res := formatRunResources(r)
		tag := RunStatusTag(r)
		if name == "" {
			fmt.Printf("  %d. %-20s  %-36s  %-14s  %s %s ago\n", i+1, utils.StyleName(r.Name), cwd, res, tag, age)
		} else {
			fmt.Printf("  %d. %-36s  %-14s  %s %s ago\n", i+1, cwd, res, tag, age)
		}
	}
	fmt.Printf("  a. Stop all\n  n. None\n\n[?] Which to stop [%s/a/n]: ", numberChoices(len(running)))

	line, err := utils.ReadLineContext(ctx)
	if err != nil {
		return nil, err
	}
	line = strings.TrimSpace(line)
	if line == "n" || line == "" {
		return nil, nil // cancelled
	}
	if line == "a" {
		return running, nil
	}
	idx, convErr := strconv.Atoi(line)
	if convErr != nil || idx < 1 || idx > len(running) {
		return nil, nil // cancelled
	}
	return []*helper.HelperRun{running[idx-1]}, nil
}
