package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

func newProjectStatusCmd() *cobra.Command {
	var jsonOutput, helpers bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show project state and what is not pinned",
		Long: `Show the project the current directory is in, or the one --project names.

- Number of pinned overlays.
- #DEP: and #SLOT: overlays that have no pin yet.
- Pins no script declares, and header errors in the scripts.
- Project files that differ from their pins.
- Number of overlays helpers used that are not pinned. --helpers lists them.
- Read-only. Use ` + "`condatainer project lock`" + ` to update the lock.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			root, err := projectRoot(false)
			if errors.Is(err, lock.ErrNoProject) {
				return printNoProjectStatus(jsonOutput)
			}
			if err != nil {
				return err
			}
			status, err := project.StatusAt(root)
			if err != nil {
				return err
			}
			if jsonOutput {
				return printJSON(status)
			}
			utils.PrintMessage("Project: %s", status.Root)
			if helpers {
				return writeHelperOverlays(cmd.OutOrStdout(), status.HelperOverlays)
			}
			pins := utils.Count(status.PinCount, "pin")
			if !status.NoBase && len(status.Problems)+len(status.Unpinned)+len(status.StalePins)+len(status.Findings)+len(status.ChangedFiles) == 0 {
				pins += ". Every dependency is pinned."
			}
			utils.PrintMessage("%s", pins)
			if status.NoBase {
				utils.PrintWarning("%s", noBase)
			}
			for _, problem := range status.Problems {
				utils.PrintWarning("%s", problem)
			}
			for _, problem := range status.UnreadGitignores {
				warnUnreadGitignore(errors.New(problem))
			}
			if len(status.Unpinned) > 0 {
				utils.PrintWarning("%s not pinned:", utils.Count(len(status.Unpinned), "dependency"))
				for _, key := range status.Unpinned {
					utils.PrintMessage("  %s", key)
				}
			}
			if len(status.StalePins) > 0 {
				utils.PrintWarning("%s no script declares:", utils.Count(len(status.StalePins), "pin"))
				for _, key := range status.StalePins {
					utils.PrintMessage("  %s", key)
				}
			}
			printScanFindings(status.Findings)
			printChangedFiles(status.Root, status.ChangedFiles)
			printUnpinnedHelperCount(status.HelperOverlays)
			printSymlinks(status.SymlinkedScripts, status.SymlinkedDirs)
			return nil
		},
	}
	cmd.Flags().BoolVar(&helpers, "helpers", false, "List the overlays helpers used here, and which are pinned")
	jsonFlag(cmd.Flags(), &jsonOutput)
	return cmd
}

// writeHelperOverlays writes the table of the overlays helpers used.
func writeHelperOverlays(out io.Writer, overlays []project.HelperOverlay) error {
	if len(overlays) == 0 {
		utils.PrintMessage("No helper has used an overlay here that can be pinned.")
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "OVERLAY\tUSED BY\tPINNED")
	for _, o := range overlays {
		pinned := "no"
		switch {
		case o.Pinned:
			pinned = "yes"
		case o.Writable:
			pinned = "no, freeze it first"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", strings.TrimPrefix(o.Overlay, lock.PathPrefix), strings.Join(o.Helpers, ", "), pinned)
	}
	return tw.Flush()
}

// printUnpinnedHelperCount prints how many overlays helpers used that are not pinned, or nothing when all are.
func printUnpinnedHelperCount(overlays []project.HelperOverlay) {
	n := 0
	for _, o := range overlays {
		if !o.Pinned {
			n++
		}
	}
	switch n {
	case 0:
	case 1:
		utils.PrintMessage("1 overlay used by helpers is not pinned (--helpers lists it).")
	default:
		utils.PrintMessage("%d overlays used by helpers are not pinned (--helpers lists them).", n)
	}
}

// printNoProjectStatus reports "no project" for `project status`, in
// whichever format was asked for.
//   - With no --project, nothing is at or above the current directory. A named directory is not searched above, so a project there is pointed out.
func printNoProjectStatus(jsonOutput bool) error {
	if jsonOutput {
		return printJSON(&project.ProjectStatus{})
	}
	if projectDir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		utils.PrintMessage("No project at or above %s.", cwd)
		utils.PrintHint("Run `condatainer project init` to create one.")
		return nil
	}
	dir, err := filepath.Abs(projectDir)
	if err != nil {
		return err
	}
	utils.PrintMessage("No project at %s.", dir)
	if above, err := lock.RootAbove(dir); err == nil {
		utils.PrintMessage("It is inside the project at %s.", above)
		return nil
	}
	utils.PrintHint("Run `condatainer project init %s` to create one.", dir)
	return nil
}

func printJSON(value any) error {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}
