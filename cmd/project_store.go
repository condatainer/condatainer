package cmd

import (
	"github.com/condatainer/condatainer/internal/project"
	"github.com/spf13/cobra"
)

func newProjectStoreCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "store",
		Short: "Manage the overlays installed inside the project",
		Long: `Manage the overlays installed inside this project.

They are in cnt-lock/images/, and only this project uses them.

An overlay is installed there:
- by ` + "`project restore -l project`" + `
- by ` + "`project restore`" + `, when a different build already has its name
- by ` + "`project store add`" + `, as a copy of an installed one

` + "`condatainer list`, `remove` and `store`" + ` leave them out.`,
	}
	cmd.AddCommand(newProjectStoreListCmd(), newProjectStoreAddCmd(), newProjectStoreShareCmd(), newProjectStoreGCCmd())
	return cmd
}

// keptAddress is the address of a build the project keeps.
func keptAddress(build project.KeptBuild) string { return storeAddress(build.Candidate) }
