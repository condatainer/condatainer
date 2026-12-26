package cmd

import (
	"github.com/spf13/cobra"
)

var proxyCmd = &cobra.Command{
	Use:   "proxy",
	Short: "Manage proxy tunnels for compute nodes",
	Long: `Let jobs on compute nodes reach the internet through a login node.

One proxy can serve all your jobs, or a job can have its own.`,
}

func init() {
	rootCmd.AddCommand(proxyCmd)
	proxyCmd.AddCommand(proxyStartCmd, proxyStopCmd, proxyStatusCmd, proxyURLCmd, proxyExportCmd)
}
