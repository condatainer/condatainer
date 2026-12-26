package cmd

import (
	"fmt"

	"github.com/condatainer/condatainer/internal/catalog/source"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var sourceIndexCmd = &cobra.Command{
	Use:   "index [flags] <path>",
	Short: "Write the index of a source",
	Long: `Write the index that clients read from a source served over HTTP.

The path is a source root folder, which holds recipes/ or helpers/.
CondaTainer reads a local folder source directly, without an index.

It validates all scripts and writes the indexes under index/:
- recipes.json and recipes.json.gz for build recipes.
- helpers.json and helpers.json.gz for helper scripts.

Exits 1 when it finds a problem.`,
	Example: `  condatainer source index .
  condatainer source index ~/my-recipes`,
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		res, out, err := source.Index(args[0])
		if err != nil {
			return err
		}
		for _, f := range res.Findings {
			fmt.Fprintln(cmd.OutOrStdout(), f)
		}
		if n := res.Errors(); n > 0 {
			return fmt.Errorf("%s in %s; no index written", utils.Count(n, "problem"), utils.Count(res.Checked, "file"))
		}
		if len(out.Changed) == 0 {
			utils.PrintMessage("Index is current: %s, %s", utils.Count(out.Recipes, "recipe"), utils.Count(out.Helpers, "helper"))
			return nil
		}
		utils.PrintMessage("Indexed %s and %s: %s written", utils.Count(out.Recipes, "recipe"), utils.Count(out.Helpers, "helper"), utils.Count(len(out.Changed), "file"))
		return nil
	},
}
