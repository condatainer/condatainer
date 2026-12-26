package cmd

import (
	"os"

	"github.com/condatainer/condatainer/internal/runtime/proxy"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var proxyStatusCmd = &cobra.Command{
	Use:   "status",
	Args:  cobra.NoArgs,
	Short: "Show proxy status",
	Run: func(cmd *cobra.Command, args []string) {
		// Per-job local proxy
		if ps, err := proxy.ReadLocalPidFile(); err == nil {
			if proxy.ProxyAlive(ps.Host, ps.Port) {
				if ps.Via != ps.Host {
					utils.PrintSuccess("Per-job proxy running on %s:%d (PID %d, via %s)", ps.Host, ps.Port, ps.PID, ps.Via)
				} else {
					utils.PrintSuccess("Per-job proxy running on %s:%d (PID %d)", ps.Host, ps.Port, ps.PID)
				}
				utils.PrintMessage("This job uses: http://%s:%d", ps.Host, ps.Port)
				warnProxyLost(ps)
				return
			}
			utils.PrintWarning("Per-job proxy on %s:%d is no longer running", ps.Host, ps.Port)
			os.Remove(proxy.LocalPidFilePath()) //nolint:errcheck
		}

		// Shared NFS proxy
		ps, err := proxy.ReadPidFile()
		if err != nil {
			utils.PrintMessage("Proxy not running")
			printLastProxyEvent()
			return
		}
		printSharedProxy(ps)
	},
}

// printSharedProxy says whether the shared proxy of a PID file runs.
//   - The PID file is removed only when the proxy is on this node and does not answer.
//   - A port that does not answer from another node may be blocked there, so the file stays.
func printSharedProxy(ps *proxy.ProxyState) {
	switch {
	case proxy.ProxyAlive(ps.Host, ps.Port):
		if ps.Via != ps.Host {
			utils.PrintSuccess("Shared proxy running on %s:%d (PID %d, via %s)", ps.Host, ps.Port, ps.PID, ps.Via)
		} else {
			utils.PrintSuccess("Shared proxy running on %s:%d (PID %d)", ps.Host, ps.Port, ps.PID)
		}
		utils.PrintMessage("Jobs will use: http://%s:%d", ps.Host, ps.Port)
		warnProxyLost(ps)
	case !ps.OnThisNode():
		utils.PrintWarning("Shared proxy on %s:%d is not reachable from this node", ps.Host, ps.Port)
	default:
		utils.PrintWarning("Shared proxy on %s:%d is no longer running", ps.Host, ps.Port)
		proxy.RemovePidFile()
		printLastProxyEvent()
	}
}

// warnProxyLost says since when a running proxy has no connection to its SSH server.
func warnProxyLost(ps *proxy.ProxyState) {
	if ps.LostSince != "" {
		utils.PrintWarning("No connection to %s since %s; reconnecting", ps.Via, ps.LostSince)
	}
}

// printLastProxyEvent says how the shared proxy last ended, from its log.
// A log that ends with anything else has no stop, which is what a kill or a restart of the node leaves.
func printLastProxyEvent() {
	line, ended := proxy.LastLogEvent()
	if line == "" {
		return
	}
	utils.PrintMessage("Last event: %s", line)
	if !ended {
		utils.PrintMessage("No stop was recorded. The process may have been killed, or the node restarted.")
	}
}
