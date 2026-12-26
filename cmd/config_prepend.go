package cmd

import "github.com/spf13/cobra"

var configPrependCmd = &cobra.Command{
	Use:   "prepend [flags] <key> <value>",
	Short: "Add a value at the front of a list",
	Long: `Add a value at the front of a list setting.

- A value already in the list is moved there.
- The values from lower layers or the default are kept.

` + configLayersHelp,
	Example:           `  condatainer config prepend channels bioconda`,
	Args:              cobra.ExactArgs(2),
	ValidArgsFunction: arrayKeyCompletion,
	SilenceUsage:      true,
	Run:               func(cmd *cobra.Command, args []string) { addToList(args[0], args[1], true) },
}

func init() {
	layerFlag(configPrependCmd, &setLayer, "Layer to write", configWriteDefault)
}
