package cmd

import (
	"context"
	"fmt"
	"os"
	"sync"

	"github.com/condatainer/condatainer/internal/server"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var serverStatusCmd = &cobra.Command{
	Use:   "status",
	Args:  cobra.NoArgs,
	Short: "Show dashboard server status across all login nodes",
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		printServerStatus(cmd.Context())
		return nil
	},
}

// printServerStatus says for each node with a PID file whether its server runs. Other nodes are asked over SSH, all at once.
//   - The PID file of a server that is known to be gone is removed.
func printServerStatus(ctx context.Context) {
	nodes := serverNodes()
	if len(nodes) == 0 {
		utils.PrintMessage("Server is not running")
		return
	}
	running, errs := make([]bool, len(nodes)), make([]error, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		wg.Go(func() { running[i], errs[i] = n.Proc().Running(ctx) })
	}
	wg.Wait()
	for i, n := range nodes {
		switch {
		case errs[i] != nil:
			utils.PrintWarning("Unknown: %s  port:%d  PID:%d  (%v)", n.Host, n.Port, n.PID, errs[i])
		case running[i]:
			utils.PrintSuccess("Running: %s  port:%d  PID:%d", n.Host, n.Port, n.PID)
			printServerLink(n.Port)
		default:
			utils.PrintMessage("No longer running: %s", n.Host)
			os.Remove(n.pidFile) //nolint:errcheck
		}
	}
}

// printServerLink prints the dashboard link, with the token, under a running server's line.
func printServerLink(port int) {
	utils.PrintLink(server.TokenLink(fmt.Sprintf("http://localhost:%d/", port)))
}
