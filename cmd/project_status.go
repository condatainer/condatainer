package cmd

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

func newProjectStatusCmd() *cobra.Command {
	var jsonOutput bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show project state and what is not pinned",
		Long: `Show the project the current directory is in, or the one --project names.

- Number of pinned overlays.
- #DEP: and #SLOT: overlays that have no pin yet.
- Pins no script declares, and header errors in the scripts.
- Project files that differ from their pins.
- Read-only. Use ` + "`condatainer project lock`" + ` to update the lock.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(_ *cobra.Command, _ []string) error {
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
			printWritableOverlays(status.WritableOverlays)
			printUnpinnedHelperOverlays(status.UnpinnedHelperOverlays)
			printManualPinUsage(status.ManualPinUsage)
			printSymlinks(status.SymlinkedScripts, status.SymlinkedDirs)
			return nil
		},
	}
	jsonFlag(cmd.Flags(), &jsonOutput)
	return cmd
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
