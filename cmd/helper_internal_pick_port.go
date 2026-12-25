package cmd

import (
	"fmt"

	"github.com/spf13/cobra"
)

var pickPortCmd = &cobra.Command{
	Use:   "pick-port",
	Short: "Print a free port of this node",
	Long: `Print a free port of this node, for an app that needs a second one.

- $CNT_HELPER_PORT already holds one for the app.
- The port is not reserved, so start what uses it right away.`,
	Example: `  PORT2=$(condatainer _helper pick-port)`,
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		port, err := pickFreePort()
		if err != nil {
			return err
		}
		fmt.Println(port)
		return nil
	},
}
