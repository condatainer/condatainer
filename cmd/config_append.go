package cmd

import "github.com/spf13/cobra"

var configAppendCmd = &cobra.Command{
	Use:   "append [flags] <key> <value>",
	Short: "Add a value at the end of a list",
	Long: `Add a value at the end of a list setting.

- A value already in the list is moved there.
- The values from lower layers or the default are kept.

` + configLayersHelp,
	Example:           `  condatainer config append bind /scratch`,
	Args:              cobra.ExactArgs(2),
	ValidArgsFunction: arrayKeyCompletion,
	SilenceUsage:      true,
	Run:               func(cmd *cobra.Command, args []string) { addToList(args[0], args[1], false) },
}

func init() {
	layerFlag(configAppendCmd, &setLayer, "Layer to write", configWriteDefault)
}
