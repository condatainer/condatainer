package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/condatainer/condatainer/internal/nodeproc"
	"github.com/condatainer/condatainer/internal/runtime/proxy"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var proxyStopCmd = &cobra.Command{
	Use:          "stop",
	Args:         cobra.NoArgs,
	Short:        "Stop the proxy",
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		return stopProxy(cmd.Context())
	},
}

// stopProxy stops the per-job proxy of this node when there is one, else the shared proxy.
//   - The PID file goes only when the proxy is known to be gone. One on a node that cannot be reached may still run.
func stopProxy(ctx context.Context) error {
	name, path := "Per-job proxy", proxy.LocalPidFilePath()
	ps, err := proxy.ReadPidFileAt(path)
	if errors.Is(err, os.ErrNotExist) {
		name, path = "Shared proxy", proxy.PidFilePath()
		ps, err = proxy.ReadPidFileAt(path)
	}
	if errors.Is(err, os.ErrNotExist) {
		utils.PrintMessage("Proxy not running")
		return nil
	}
	if err != nil {
		return err
	}
	switch err := ps.Stop(ctx); {
	case errors.Is(err, nodeproc.ErrNotRunning):
		os.Remove(path) //nolint:errcheck
		utils.PrintMessage("%s on %s:%d had already ended", name, ps.Host, ps.Port)
		return nil
	case errors.Is(err, nodeproc.ErrNodeUnreachable):
		return proxyUnknown(ps, err)
	case err != nil:
		return fmt.Errorf("cannot stop the proxy on %s:%d: %w", ps.Host, ps.Port, err)
	}
	utils.PrintSuccess("%s on %s:%d stopped", name, ps.Host, ps.Port)
	return nil
}
