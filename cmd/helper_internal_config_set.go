package cmd

import (
	"errors"
	"os"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/spf13/cobra"
)

var helperConfigSetCmd = &cobra.Command{
	Use:   "config-set [flags] <key> <value>",
	Short: "Save a default for the next runs of this helper",
	Long: `Save a default for the next runs of this helper.

- Use it for a value the first run works out, such as a generated name.
- A key is param.NAME, slot.NAME or a run setting such as cpu.
- The helper must declare the parameter or slot.`,
	Example: `  condatainer _helper config-set param.machine_name "$NAME"`,
	Args:    cobra.ExactArgs(2),
	RunE:    runHelperConfigSet,
}

// runHelperConfigSet saves key=value to the saved config of the helper named by $CNT_HELPER_NAME, as `helper config <name> set` does from the login node.
//   - The key and value are checked as `helper config` checks them: a run setting, slot.NAME or param.NAME, in its exact case.
func runHelperConfigSet(cmd *cobra.Command, args []string) error {
	cmd.SilenceUsage = true
	name := os.Getenv("CNT_HELPER_NAME")
	if name == "" {
		return errors.New("$CNT_HELPER_NAME is not set")
	}
	var h helperscript.Header
	if scriptPath, err := config.FindHelperScript(name); err == nil {
		h, _ = helperscript.Read(scriptPath)
	}
	if err := helper.CheckConfigKey(h, args[0], args[1]); err != nil {
		return err
	}
	return helper.SetHelperConfigKey(name, args[0], args[1])
}
