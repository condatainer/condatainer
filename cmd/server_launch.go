package cmd

import (
	"github.com/condatainer/condatainer/internal/server"
	"github.com/spf13/cobra"
)

var serverLaunchCmd = &cobra.Command{
	Use:   "launch [flags] dir",
	Args:  cobra.ExactArgs(1),
	Short: "Start a worker unless one is already running",
	Long: `Start a worker unless one is already running.

The socket is dir/<user>/server.sock, for the user who runs it.
- The folder dir/<user> must exist, owned by the user and closed to others.

It returns when the worker is ready, and the worker goes on in the background.
- If it does not start, see the worker log in user's state directory.`,

	Example: `  # In sudoers, let the front's account run it as the users of a group
  www-data ALL=(%cnt-users) NOPASSWD: /opt/condatainer/bin/condatainer server launch /run/condatainer

  # The front runs it as alice
  sudo -n -u alice /opt/condatainer/bin/condatainer server launch /run/condatainer`,
	RunE: runServerLaunch,
}

func runServerLaunch(cmd *cobra.Command, args []string) error {
	cmd.SilenceUsage = true
	return server.Launch(args[0])
}
