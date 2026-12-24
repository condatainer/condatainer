package cmd

import (
	"strings"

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
func addKindFlag(cmd *cobra.Command, kind *string, kinds ...string) {
	cmd.Flags().StringVar(kind, "kind", "", "Kind of a file outside recipes/ and helpers/: "+strings.Join(kinds[:len(kinds)-1], ", ")+" or "+kinds[len(kinds)-1])
	_ = cmd.RegisterFlagCompletionFunc("kind", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return kinds, cobra.ShellCompDirectiveNoFileComp
	})
}
