package cmd

import (
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

func newProjectRegistryUnsetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "unset",
		Short: "Clear the repository to publish to",
		Long: `Clear the repository the project publishes to.

- ` + "`project registry push`" + ` cannot publish until one is set again.
- Published overlays stay, and ` + "`project restore`" + ` can still download them.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			root, err := projectRoot(true)
			if err != nil {
				return err
			}
			l, held, err := lock.LoadForWrite(cmd.Context(), root)
			if err != nil {
				return err
			}
			defer held.Close() //nolint:errcheck
			if l.OCI.Empty() {
				utils.PrintMessage("No registry was recorded.")
				return nil
			}
			was := l.OCI.Push
			l.OCI = lock.OCI{}
			if err := lock.Publish(root, l); err != nil {
				return err
			}
			utils.PrintSuccess("No longer publishing to %s", was)
			return nil
		},
	}
}
