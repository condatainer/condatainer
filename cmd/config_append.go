package cmd

import "github.com/spf13/cobra"

var configAppendCmd = &cobra.Command{
	Use:   "append [flags] <key> <value>",
	Short: "Append a value to an array config key",
	Long: `Append a value to an array config key (lowest search priority).

` + configLayersHelp,
	Example:           `  condatainer config append bind /scratch`,
	Args:              cobra.ExactArgs(2),
	ValidArgsFunction: arrayKeyCompletion,
	SilenceUsage:      true,
	Run:               func(cmd *cobra.Command, args []string) { addToList(args[0], args[1], false) },
}

func init() {
	layerFlag(configAppendCmd, &setLayer, "Layer to write", "")
}
