package cmd

import (
	"github.com/condatainer/condatainer/internal/catalog/source"
	"github.com/condatainer/condatainer/internal/utils/choice"
	"github.com/spf13/cobra"
)

var sourceCmd = &cobra.Command{
	Use:   "source",
	Short: "Draft, check, index, format and update the files of a source",
}

func init() {
	rootCmd.AddCommand(sourceCmd)
	sourceCmd.AddCommand(sourceLintCmd, sourceIndexCmd, sourceFormatCmd, sourceUpdateCmd, sourceDraftCmd)
}

// addKindFlag adds --kind to a member that reads files outside recipes/ and helpers/. kinds are the values it takes.
func addKindFlag(cmd *cobra.Command, kind *string, kinds ...source.Kind) {
	choiceFlag(cmd, kind, "kind", "", choice.Of(kinds...), "Kind of a file outside recipes/ and helpers/", "")
}
