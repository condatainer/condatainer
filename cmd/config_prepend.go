package cmd

import "github.com/spf13/cobra"

var configPrependCmd = &cobra.Command{
	Use:   "prepend [flags] <key> <value>",
	Short: "Prepend a value to an array config key (highest priority)",
	Long: `Prepend a value to an array config key (highest search priority).

` + configLayersHelp,
	Example:           `  condatainer config prepend channels bioconda`,
	Args:              cobra.ExactArgs(2),
	ValidArgsFunction: arrayKeyCompletion,
	SilenceUsage:      true,
	Run:               func(cmd *cobra.Command, args []string) { addToList(args[0], args[1], true) },
}

func init() {
	layerFlag(configPrependCmd, &setLayer, "Layer to write", "")
}
