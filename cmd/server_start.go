package cmd

import (
	"fmt"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/server"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var serverStartCmd = &cobra.Command{
	Use:   "start",
	Args:  cobra.NoArgs,
	Short: "Start the dashboard server in the background",
	Long: `Start the dashboard server in the background.

- By default the server exits when your SSH session ends.
- --daemon keeps it running.
- --rotate-token replaces the dashboard token.
- The token is in ~/.local/state/condatainer/server.token.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		if err := requireLoginNode(cmd); err != nil {
			return err
		}

		if serverStartRotateToken {
			if err := rotateServerToken(); err != nil {
				return err
			}
		}

		pidFile := config.GetServerPidFilePath()
		if server.IsAlive(pidFile) {
			if ss, err := server.ReadState(pidFile); err == nil {
				utils.PrintMessage("Server already running at:")
				utils.PrintLink(server.TokenLink(fmt.Sprintf("http://localhost:%d/", ss.Port)))
				utils.PrintMessage("Log: %s", config.GetServerLogPath())
				if serverStartPort != 0 && serverStartPort != ss.Port {
					utils.PrintWarning("--port %d was not used. To change the port, run: condatainer server restart --port %d", serverStartPort, serverStartPort)
				}
				return nil
			}
		}

		return startServerOn(serverStartPort, 0, serverStartDaemon)
	},
}

var (
	serverStartPort   int
	serverStartDaemon bool

	serverStartRotateToken bool
)

func init() {
	serverStartCmd.Flags().IntVarP(&serverStartPort, "port", "p", 0, "Port to listen on (remembered for the next start)")
	serverStartCmd.Flags().BoolVar(&serverStartDaemon, "daemon", false, "Keep running after SSH logout")
	serverStartCmd.Flags().BoolVar(&serverStartRotateToken, "rotate-token", false, "Replace the dashboard token")
}
