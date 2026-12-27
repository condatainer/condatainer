package cmd

import (
	"fmt"

	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

func newProjectSelectMatchCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "set-match [flags] <identity|equivalence>",
		Short: "Choose which installed builds this project accepts",
		Long: `Choose how strictly installed overlays must match the project's pins.

- equivalence: an equivalent build is accepted, and reported (default).
- identity: only the pinned build is accepted.

With identity:
- ` + "`project restore`" + ` fetches or rebuilds the exact build.
- ` + "`run`" + ` and ` + "`exec`" + ` stop if only an equivalent build is installed.

The choice is saved in the lock.`,
		Example: `  condatainer project set-match identity     # Require the exact pinned builds
  condatainer project set-match equivalence  # Accept equivalent builds`,
		Args:              cobra.ExactArgs(1),
		SilenceUsage:      true,
		ValidArgsFunction: firstArgCompletion(lock.Matches.Names()),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, err := lock.Matches.Parse(args[0])
			if err != nil {
				return fmt.Errorf("unknown match %q: %w", args[0], err)
			}
			mode := lock.Match(name)
			root, err := projectRoot(true)
			if err != nil {
				return err
			}
			current, held, err := lock.LoadForWrite(cmd.Context(), root)
			if err != nil {
				return err
			}
			defer held.Close() //nolint:errcheck
			current.Match = mode
			accepted := "Only the pinned builds are accepted"
			if mode == lock.MatchEquivalence {
				current.Match, accepted = "", "Equivalent builds are accepted too"
			}
			if err := lock.Publish(root, current); err != nil {
				return err
			}
			utils.PrintSuccess("%s. The pins are unchanged.", accepted)
			return nil
		},
	}
}
