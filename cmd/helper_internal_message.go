package cmd

import (
	"errors"
	"fmt"
	"os"

	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var serverMessageCmd = &cobra.Command{
	Use:   "message [flags] <text>",
	Short: "Append a message to the helper messages file (called from compute node)",
	Args: func(cmd *cobra.Command, args []string) error {
		if len(args) != 1 {
			return errors.New("give the message as one quoted text")
		}
		return nil
	},
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		id := serverMessageID
		if id == "" {
			id = os.Getenv("CNT_HELPER_ID")
		}
		if id == "" {
			return fmt.Errorf("--id or $CNT_HELPER_ID is required")
		}
		level := serverMessageLevel
		switch level {
		case "info", "warn", "error":
		case "":
			level = "info"
		default:
			utils.PrintWarning("unknown level %s: the message is shown as info", level)
			level = "info"
		}
		return helper.AppendEvent(id, helper.StateEvent{Type: "msg", Level: level, Text: args[0]})
	},
}

var (
	serverMessageID    string
	serverMessageLevel string
)

func init() {
	serverMessageCmd.Flags().StringVar(&serverMessageID, "id", "", "Helper run ID (defaults to $CNT_HELPER_ID)")
	serverMessageCmd.Flags().StringVar(&serverMessageLevel, "level", "info", "Message level: info|warn|error")
}
