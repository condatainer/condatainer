package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	ui "github.com/condatainer/condatainer/cmd/internal/ui"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/server"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var helperStatusCmd = &cobra.Command{
	Use:   "status [flags] [name]",
	Short: "Show running helpers and a helper's recent runs",
	Long: `Show running helpers and a helper's recent runs.

- With no name, it lists every running helper and its link.
- With a name, it also lists that helper's finished runs, newest first.
- A run's number starts it again: ` + "`helper run <name> --rerun <number>`" + `.
- With a name in a project, it prints a command with the last used overlays.
- The dashboard is started when it is not running, since the links need it.`,
	Example: `  condatainer helper status
  condatainer helper status rstudio-server
  condatainer helper status rstudio-server -n 10`,
	Args:              cobra.MaximumNArgs(1),
	SilenceUsage:      true,
	RunE:              runHelperStatus,
	ValidArgsFunction: completeHelperScripts,
}

var (
	helperStatusRecent  int
	helperStatusNoTrunc bool
)

func init() {
	helperStatusCmd.Flags().IntVarP(&helperStatusRecent, "recent", "n", 5, "Finished runs to show with a name; 0 for none")
	helperStatusCmd.Flags().BoolVar(&helperStatusNoTrunc, "no-trunc", false, "Do not cut long directories")
}

func runHelperStatus(cmd *cobra.Command, args []string) error {
	refuseInsideJob(cmd)
	name := ""
	if len(args) > 0 {
		name = args[0]
	}
	if err := checkStatusName(name); err != nil {
		return err
	}
	if statusNeedsServer(name) {
		helper.EnsureServer()
	}
	width := terminalWidth()
	if helperStatusNoTrunc {
		width = 0
	}
	return writeHelperStatus(cmd.OutOrStdout(), name, helperStatusRecent, width)
}

// checkStatusName refuses a name that is not installed and has no run. An empty name passes.
func checkStatusName(name string) error {
	if name == "" {
		return nil
	}
	if _, err := config.FindHelperScript(name); err == nil {
		return nil
	}
	running, err := helper.RunningHelpers(name)
	if err != nil {
		return err
	}
	if len(running) == 0 && len(helper.FinishedRuns(name)) == 0 {
		return helper.NotFound(name)
	}
	return nil
}

// statusNeedsServer reports whether `helper status` starts the user's own server. With a site dashboard, only a running helper it cannot open needs one.
func statusNeedsServer(name string) bool {
	if helper.SiteURL() == "" {
		return true
	}
	running, _ := helper.RunningHelpers(name)
	return slices.ContainsFunc(running, (*helper.HelperRun).NeedsServer)
}

// writeHelperStatus lists the running helpers, of one helper when name is set. With a name it then lists up to recent finished runs and the project's newest overlays here.
//   - width is the terminal width. A directory is cut from the left to fit it, and 0 cuts nothing.
//   - A running helper's start and ready events are recorded first, so its node and link show when nothing else recorded them.
func writeHelperStatus(w io.Writer, name string, recent, width int) error {
	running, err := helper.RunningHelpers(name)
	if err != nil {
		return err
	}
	for _, r := range running {
		helper.RecordStartReady(r)
	}
	finished := helper.FinishedRuns(name)
	if name == "" || recent < 0 {
		finished = nil
	} else if len(finished) > recent {
		finished = finished[:recent]
	}

	switch {
	case len(running) > 0:
		indent := ""
		if name != "" {
			fmt.Fprintln(w, utils.StyleTitle("Running:"))
			indent = "  "
		}
		writeRunning(w, running, indent)
	case name != "":
		fmt.Fprintf(w, "No %s helper running.\n", name)
	default:
		fmt.Fprintln(w, "No helpers running.")
	}
	if len(finished) > 0 {
		fmt.Fprintln(w, utils.StyleTitle("Recent:"))
		writeRecent(w, finished, width)
	}
	if name != "" {
		if line := projectRunLine(name); line != "" {
			fmt.Fprintf(w, "%s\n  %s\n", utils.StyleTitle("Project (here):"), line)
		}
	}
	return nil
}

// writeRunning prints each running helper on one line, with its directory and link under it as a tree.
//   - The line is the run id, its resources, its status and its age. The helper's name in the id is styled.
//   - indent is put before every line: none under no heading, and two spaces under the Running: heading.
func writeRunning(w io.Writer, running []*helper.HelperRun, indent string) {
	serverPort := config.GetRunningServerPort()
	idW, resW := 0, 0
	for _, r := range running {
		idW, resW = max(idW, len(r.ID)), max(resW, len(ui.FormatRunResources(r)))
	}
	for _, r := range running {
		tag := ui.RunStatusTag(r)
		id := styledRunID(r) + strings.Repeat(" ", idW-len(r.ID))
		fmt.Fprintf(w, "%s%s  %-*s  %s %s ago\n", indent, id, resW, ui.FormatRunResources(r), tag, ui.FormatAge(time.Since(r.StartedAt)))
		var children []string
		if r.CWD != "" {
			children = append(children, ui.HomeRelative(r.CWD))
		}
		if url := r.AccessURL(serverPort); url != "" {
			children = append(children, server.TokenLink(url))
		}
		for i, child := range children {
			branch := "├─"
			if i == len(children)-1 {
				branch = "└─"
			}
			fmt.Fprintf(w, "%s  %s %s\n", indent, branch, child)
		}
	}
}

// styledRunID is the run id with the helper's name at its start styled, and the rest plain.
func styledRunID(r *helper.HelperRun) string {
	if r.Name == "" || !strings.HasPrefix(r.ID, r.Name) {
		return utils.StyleName(r.ID)
	}
	return utils.StyleName(r.Name) + strings.TrimPrefix(r.ID, r.Name)
}

// writeRecent prints finished runs, numbered from 1, as helper run --rerun counts them.
//   - The newest run, when it failed, has its log path under it.
func writeRecent(w io.Writer, runs []*helper.HelperRun, width int) {
	type row struct{ num, res, cwd, ended, status string }
	rows := make([]row, len(runs))
	numW, resW, endW, statusW := len(fmt.Sprint(len(runs))), 0, 0, 0
	for i, r := range runs {
		ended := r.StartedAt
		if r.EndedAt != nil {
			ended = *r.EndedAt
		}
		cwd := "(no cwd)"
		if r.CWD != "" {
			cwd = ui.HomeRelative(r.CWD)
		}
		rows[i] = row{fmt.Sprint(i + 1), ui.FormatRunResources(r), cwd, "ended " + ui.FormatAge(time.Since(ended)) + " ago", r.Status}
		resW, endW, statusW = max(resW, len(rows[i].res)), max(endW, len(rows[i].ended)), max(statusW, len(r.Status))
	}
	cwdWidth := 0
	for _, r := range rows {
		cwdWidth = max(cwdWidth, len(r.cwd))
	}
	if width > 0 {
		fixed := 2 + numW + 2 + resW + 2 + 2 + endW + 2 + statusW
		cwdWidth = min(cwdWidth, max(width-fixed, 10))
	}
	for _, r := range rows {
		fmt.Fprintf(w, "  %*s  %-*s  %-*s  %-*s  %s\n", numW, r.num, resW, r.res, cwdWidth, cutLeft(r.cwd, cwdWidth), endW, r.ended, r.status)
	}
	if runs[0].Status == "failed" {
		if log := helper.JobLogFilePath(runs[0].ID); utils.FileExists(log) {
			fmt.Fprintf(w, "  %*s  Log: %s\n", numW, "", ui.HomeRelative(log))
		}
	}
}

// projectRunLine is the `helper run` command that starts name with the overlays the project last used at the current directory, or "" when there is none.
func projectRunLine(name string) string {
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	standing, err := project.StandingAt(cwd)
	if err != nil || standing == nil {
		return ""
	}
	location, err := filepath.Rel(standing.Root, cwd)
	if err != nil {
		return ""
	}
	scriptPath, err := config.FindHelperScript(name)
	if err != nil {
		return ""
	}
	h, err := helperscript.Read(scriptPath)
	if err != nil {
		return ""
	}
	distro := standing.DefaultDistro()
	used, err := helper.ListReusable(standing.Root, name, filepath.ToSlash(location), h.Slots, distro)
	if err != nil || len(used) == 0 {
		return ""
	}
	parts := []string{"condatainer helper run " + name}
	for _, slot := range helper.RestoreSlots(h.Slots, used[0].Slots, distro) {
		parts = append(parts, "--slot "+slot)
	}
	for _, overlay := range used[0].Overlays {
		parts = append(parts, "-o "+overlay)
	}
	return strings.Join(parts, " ")
}

// cutLeft cuts s from the left to n runes, with … in front of what is left. A shorter s is returned whole.
func cutLeft(s string, n int) string {
	runes := []rune(s)
	if n <= 0 || len(runes) <= n {
		return s
	}
	if n == 1 {
		return "…"
	}
	return "…" + string(runes[len(runes)-n+1:])
}
