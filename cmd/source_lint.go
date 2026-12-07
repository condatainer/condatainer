package cmd

import (
	"fmt"

	"github.com/condatainer/condatainer/internal/catalog/source"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var sourceLintCmd = &cobra.Command{
	Use:   "lint [flags] <path>...",
	Short: "Report every problem in the files of a source",
	Long: `Read each file with the reader of its kind and report every problem.

The path is a source root folder, a subfolder, or a file.

The kind of a file is inferred from the path you give:
- A path with recipes/ in it is a build recipe.
- A path in helpers/ is a helper script.
- Any other file, such as a run script, needs --kind.

It checks the notation of each script, and also reports:
- A list that is not in the order its sort= says.
- A build recipe that never reads $CNT_BUILD_PREFIX.
- Two recipes that build the same module.
- A #MIN_VERSION: that is missing or too low.

--fix writes the #MIN_VERSION: line. Exits 1 when it finds a problem.`,
	Example: `  condatainer source lint .
  condatainer source lint recipes/star
  condatainer source lint --fix .
  condatainer source lint --kind run analysis.sh`,
	Args:         cobra.MinimumNArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		kind, err := source.ParseKind(sourceLintKind)
		if err != nil {
			return err
		}
		check := source.Lint
		if sourceLintFix {
			check = source.Fix
		}
		res, err := check(args, kind)
		if err != nil {
			return err
		}
		for _, path := range res.Changed {
			utils.PrintMessage("Fixed %s", path)
		}
		for _, f := range res.Findings {
			fmt.Fprintln(cmd.OutOrStdout(), f)
		}
		if res.Errors() == 0 {
			utils.PrintMessage("Checked %d file(s): no problem", res.Checked)
		}
		if n := res.Errors(); n > 0 {
			return fmt.Errorf("%d problem(s) in %d file(s) checked", n, res.Checked)
		}
		return nil
	},
}

var (
	sourceLintKind string
	sourceLintFix  bool
)

func init() {
	addKindFlag(sourceLintCmd, &sourceLintKind, "build", "run", "helper")
	sourceLintCmd.Flags().BoolVar(&sourceLintFix, "fix", false, "Write the #MIN_VERSION: a file needs")
}
