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
- A build recipe with no $CNT_BUILD_PREFIX, or a #DEP: it may not have.
- A module built twice, or with a name that fits no registry tag.
- A bad #! line. In a build recipe, one that is not bash is a warning.
- A #MIN_VERSION: that is missing or too low.
- A deprecated or retired name.

A retired name is a problem, and a deprecated name is a warning.
With --level deprecated, a deprecated name is a problem too.

--fix renames the names that are problems and writes the #MIN_VERSION: line.
Exits 1 when it finds a problem.`,
	Example: `  condatainer source lint .
  condatainer source lint recipes/star
  condatainer source lint --fix .
  condatainer source lint --fix --level deprecated .
  condatainer source lint --kind run analysis.sh`,
	Args:         cobra.MinimumNArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		kind, err := source.ParseKind(sourceLintKind)
		if err != nil {
			return err
		}
		level, err := source.ParseLevel(sourceLintLevel)
		if err != nil {
			return err
		}
		check := source.Lint
		if sourceLintFix {
			check = source.Fix
		}
		res, err := check(args, kind, level)
		if err != nil {
			return err
		}
		for _, path := range res.Changed {
			utils.PrintMessage("Fixed %s", path)
		}
		for _, f := range res.Findings {
			fmt.Fprintln(cmd.OutOrStdout(), f)
		}
		switch warnings := len(res.Findings); {
		case res.Errors() > 0:
		case warnings > 0:
			utils.PrintMessage("Checked %d file(s): %d warning(s)", res.Checked, warnings)
		default:
			utils.PrintMessage("Checked %d file(s): no problem", res.Checked)
		}
		if n := res.Errors(); n > 0 {
			return fmt.Errorf("%d problem(s) in %d file(s) checked", n, res.Checked)
		}
		return nil
	},
}

var (
	sourceLintKind  string
	sourceLintLevel string
	sourceLintFix   bool
)

func init() {
	addKindFlag(sourceLintCmd, &sourceLintKind, "build", "run", "helper")
	sourceLintCmd.Flags().BoolVar(&sourceLintFix, "fix", false, "Rename old names and write #MIN_VERSION:")
	sourceLintCmd.Flags().StringVar(&sourceLintLevel, "level", string(source.LevelRetired), "Names that are problems: retired or deprecated")
	_ = sourceLintCmd.RegisterFlagCompletionFunc("level", cobra.FixedCompletions(
		[]string{string(source.LevelRetired), string(source.LevelDeprecated)}, cobra.ShellCompDirectiveNoFileComp))
}
