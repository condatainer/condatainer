package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/condatainer/condatainer/internal/nodeproc"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var serverStopCmd = &cobra.Command{
	Use:   "stop [flags] [node]",
	Short: "Stop the dashboard server",
	Long: `Stop the dashboard server.

- Without arguments, it stops the server on the current login node.
- A node name (or part of one) stops the server on another login node.`,
	Example: `  condatainer server stop         # Stop the local server
  condatainer server stop login2  # Stop the server on the node matching login2`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		if err := requireLoginNode(cmd); err != nil {
			return err
		}

		pattern := serverStopNodeFlag
		if pattern == "" && len(args) > 0 {
			pattern = args[0]
		}
		return stopServer(cmd.Context(), pattern)
	},
}

var serverStopNodeFlag string

func init() {
	serverStopCmd.Flags().StringVarP(&serverStopNodeFlag, "node", "n", "", "Login node to stop (partial match, e.g. login2)")
}

var (
	errNoServerMatch      = errors.New("no server on a node that matches")
	errManyServersMatched = errors.New("more than one node matches")
)

// stopServer stops the server of the node that pattern names, or of this node when it is empty.
//   - The PID file goes only when the server is known to be gone. One on a node that cannot be reached may still run.
func stopServer(ctx context.Context, pattern string) error {
	here, _ := os.Hostname()
	node, err := findServer(serverNodes(), pattern, here)
	if errors.Is(err, errNoServerMatch) && pattern == "" {
		utils.PrintMessage("Server is not running on %s", here)
		return nil
	}
	if err != nil {
		return err
	}
	switch err := node.Proc().Stop(ctx); {
	case errors.Is(err, nodeproc.ErrNotRunning):
		os.Remove(node.pidFile) //nolint:errcheck
		utils.PrintMessage("Server on %s had already ended", node.Host)
		return nil
	case errors.Is(err, nodeproc.ErrNodeUnreachable):
		return serverUnknown(node, err)
	case err != nil:
		return fmt.Errorf("cannot stop the server on %s (PID %d): %w", node.Host, node.PID, err)
	}
	utils.PrintSuccess("Server on %s (PID %d) stopped", node.Host, node.PID)
	return nil
}

// findServer returns the one server whose node matches pattern, or that is on here when pattern is empty.
//   - A full name, or the name before the first dot, wins over a part of a name.
func findServer(nodes []serverNode, pattern, here string) (serverNode, error) {
	var full, part []serverNode
	for _, n := range nodes {
		switch {
		case pattern == "":
			if n.Host == here {
				return n, nil
			}
		case n.Host == pattern || strings.HasPrefix(n.Host, pattern+"."):
			full = append(full, n)
		case strings.Contains(n.Host, pattern):
			part = append(part, n)
		}
	}
	found := full
	if len(found) == 0 {
		found = part
	}
	switch len(found) {
	case 0:
		return serverNode{}, fmt.Errorf("%w: %s", errNoServerMatch, pattern)
	case 1:
		return found[0], nil
	}
	var hosts []string
	for _, n := range found {
		hosts = append(hosts, n.Host)
	}
	return serverNode{}, fmt.Errorf("%w %s: %s", errManyServersMatched, pattern, strings.Join(hosts, ", "))
}
