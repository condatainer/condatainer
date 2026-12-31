package cmd

import (
	"os"
	"strings"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/spf13/cobra"
)

var helperCmd = &cobra.Command{
	Use:   "helper",
	Short: "Run web apps like RStudio on HPC",
	Long: `Run web apps like RStudio inside CondaTainer on HPC.

- A helper runs the app in a job and gives you a link to open in your browser.
- Get one with ` + "`helper add <name>`" + `, and start it with ` + "`helper run <name>`" + `.
- ` + "`helper status`" + ` lists what runs, with its links.
- It cannot run inside a container or a scheduler job.`,
}

var (
	helperSources []string
	helperLayer   string
	helperForce   bool
)

func init() {
	rootCmd.AddCommand(helperCmd)
	helperCmd.AddCommand(helperRunCmd, helperStatusCmd, helperStopCmd, helperConfigCmd, helperAvailCmd, helperAddCmd, helperRemoveCmd,
		helperUpgradeCmd, helperListCmd, helperPathCmd)
}

// sourceFlag adds --source to a command that reads the configured sources.
func sourceFlag(c *cobra.Command) {
	c.Flags().StringArrayVarP(&helperSources, "source", "s", nil, "Use only this configured source, in flag order (repeatable)")
	c.RegisterFlagCompletionFunc("source", sourceHandleCompletion) //nolint:errcheck
}

// completeHelperScripts provides shell completion for helper script names
func completeHelperScripts(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	// Only complete the first argument (script name), then return to default file completion
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveDefault
	}

	// Collect scripts from all search paths (user → system)
	seen := make(map[string]bool)
	var scripts []string

	for _, dir := range config.GetHelperScriptSearchPaths() {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}

		for _, entry := range entries {
			name := entry.Name()
			// Skip hidden files and directories
			if !entry.IsDir() && !strings.HasPrefix(name, ".") {
				if !seen[name] {
					seen[name] = true
					scripts = append(scripts, name)
				}
			}
		}
	}

	return scripts, cobra.ShellCompDirectiveNoFileComp
}

// refuseInsideJob exits when a helper command runs inside a container or a scheduler job.
func refuseInsideJob(cmd *cobra.Command) {
	if config.IsInsideContainer() {
		cmd.SilenceUsage = true
		ExitWithError("helper commands are not available inside a container")
	}
	if jobenv.IsInsideJob() {
		cmd.SilenceUsage = true
		ExitWithError("helper commands are not available inside a scheduler job")
	}
}

// helperLayerFlag reads --layer, or exits on a name that is not a layer.
func helperLayerFlag(cmd *cobra.Command) config.DataLayer {
	if helperLayer == "" {
		return ""
	}
	layer, err := config.ParseDataLayer(helperLayer)
	if err != nil {
		cmd.SilenceUsage = true
		ExitWithError("%v", err)
	}
	return layer
}
