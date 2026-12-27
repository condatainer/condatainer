package cmd

import (
	"errors"
	"fmt"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/nodeproc"
	"github.com/condatainer/condatainer/internal/server"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var serverRestartCmd = &cobra.Command{
	Use:   "restart",
	Args:  cobra.NoArgs,
	Short: "Restart the dashboard server (stop + start)",
	Long:  `Restart the dashboard server: stop it, then start it.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		if err := requireLoginNode(cmd); err != nil {
			return err
		}
		ss, err := server.ReadState(config.GetServerPidFilePath())
		if err := checkRestartPort(ss, serverRestartPort); err != nil {
			return err
		}
		if serverRestartRotateToken {
			if err := rotateServerToken(); err != nil {
				return err
			}
		}

		// Keep the running server's daemon mode unless --daemon was given.
		daemon := serverRestartDaemon
		if !cmd.Flags().Changed("daemon") && ss != nil {
			daemon = ss.Daemon
		}

		if err != nil {
			utils.PrintMessage("Server is not running; starting it")
			return startServerOn(serverRestartPort, 0, daemon)
		}
		switch err := ss.Proc().Stop(cmd.Context()); {
		case errors.Is(err, nodeproc.ErrNotRunning):
			utils.PrintMessage("Server is not running; starting it")
		case err != nil:
			return fmt.Errorf("cannot stop the server (PID %d): %w", ss.PID, err)
		default:
			utils.PrintMessage("Server (PID %d) stopped", ss.PID)
		}
		return startServerOn(serverRestartPort, ss.Port, daemon)
	},
}

var (
	serverRestartPort   int
	serverRestartDaemon bool

	serverRestartRotateToken bool
)

func init() {
	serverRestartCmd.Flags().IntVarP(&serverRestartPort, "port", "p", 0, "New port, also for later starts (default: current port)")
	serverRestartCmd.Flags().BoolVar(&serverRestartDaemon, "daemon", false, "Keep running after SSH logout (default: current mode)")
	serverRestartCmd.Flags().BoolVar(&serverRestartRotateToken, "rotate-token", false, "Replace the dashboard token")
}

// checkRestartPort refuses a new port the server could not listen on, before the server that runs is stopped.
// asked is the value of --port, or 0. ss is the last server of this node, or nil.
func checkRestartPort(ss *config.ServerState, asked int) error {
	if asked == 0 || ss != nil && ss.Port == asked && ss.Proc().RunsHere() {
		return nil
	}
	return portError(server.CheckPort(asked))
}
