package cmd

import (
	"github.com/condatainer/condatainer/internal/server"
	"github.com/condatainer/condatainer/internal/settings"
	"github.com/spf13/cobra"
)

var serverWorkerCmd = &cobra.Command{
	Use:   "worker [flags] --socket path",
	Args:  cobra.NoArgs,
	Short: "Serve the dashboard on a Unix socket",
	Long: `Serve the dashboard on a Unix socket, in the foreground.

- Socket permission controls the access, so there is no sign-in token.
- The socket folder must exist, owned by current user and others not accessible.
- In a setgid folder, the folder's group can also open the socket.
- Helpers that need own web addresses are not supported.
- It exits when unused, after the time in server.worker_idle.`,
	Example: `  # Make a private folder on the login node, then start the worker
  mkdir -m 700 /tmp/cnt-$USER
  condatainer server worker --socket /tmp/cnt-$USER/server.sock

  # On personal computer, forward a port to the socket and open localhost:8000
  ssh -L 8000:/tmp/cnt-alice/server.sock alice@login`,
	RunE: runServerWorker,
}

var serverWorkerSocket string

func init() {
	serverWorkerCmd.Flags().StringVar(&serverWorkerSocket, "socket", "", "Socket file to listen on (full path)")
	serverWorkerCmd.MarkFlagRequired("socket") //nolint:errcheck
	settings.AddFlag(serverWorkerCmd.Flags(), "server.worker_idle", "idle", settings.Usage("Exit after this long unused, e.g. 30m (0: never)"))
}

func runServerWorker(cmd *cobra.Command, args []string) error {
	cmd.SilenceUsage = true
	return server.RunWorker(serverWorkerSocket)
}
