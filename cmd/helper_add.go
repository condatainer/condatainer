package cmd

import (
	"errors"
	"fmt"
	"os"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper"
	"github.com/spf13/cobra"
)

var helperAddCmd = &cobra.Command{
	Use:   "add [flags] <name>...",
	Short: "Add helpers from the sources",
	Long: `Add helpers from the sources.

- The layer they go in is printed.
- When several sources offer a name, the first configured source is used.
- ` + "`helper avail`" + ` lists the names.`,
	Example: `  condatainer helper add code-server
  condatainer helper add code-server rstudio-server -l e
  condatainer helper add code-server --force`,
	Args:         cobra.MinimumNArgs(1),
	SilenceUsage: true,
	PreRunE: func(cmd *cobra.Command, args []string) error {
		return config.SelectSources(helperSources)
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		refuseInsideJob(cmd)
		err := helper.Add(cmd.Context(), args, helperLayerFlag(cmd), helperForce, os.Stdout)
		return withForceHint(err)
	},
}

func init() {
	sourceFlag(helperAddCmd)
	layerFlag(helperAddCmd, &helperLayer, "Layer to add to", " (default: the furthest writable layer)")
	helperAddCmd.Flags().BoolVar(&helperForce, "force", false, "Replace a helper that is already there, even one you wrote or edited")
}

// withForceHint adds the flag that replaces a helper to an error that says one is there already.
func withForceHint(err error) error {
	if errors.Is(err, helper.ErrAlreadyAdded) || errors.Is(err, helper.ErrUnrecorded) {
		return fmt.Errorf("%w\nUse --force to replace a helper that is already there", err)
	}
	return err
}
