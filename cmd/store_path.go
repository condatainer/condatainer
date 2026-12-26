package cmd

import (
	"fmt"
	"os"

	"github.com/condatainer/condatainer/internal/store"
	"github.com/spf13/cobra"
)

func newStorePathCmd() *cobra.Command {
	var identity, layer string
	cmd := &cobra.Command{
		Use:   "path [flags] <name>@<identity>",
		Short: "Print the file path of one exact build",
		Long: `Print the file path of one exact build, for use in a script.

- When several layers have the build, it prints the nearest one.
- It fails when no build matches, or several different ones do.`,
		Example: `  condatainer store path star/2.7.11b@9f2c1ab
  condatainer store path star/2.7.11b --identity 9f2c1ab`,
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(_ *cobra.Command, args []string) error {
			name, query, err := splitStoreAddress(args[0], identity)
			if err != nil {
				return err
			}
			dirs, err := storeLayerDirs(layer)
			if err != nil {
				return err
			}
			candidate, _, err := store.ResolveIdentity(name, query, dirs)
			if err != nil {
				return inLayer(dirs, err)
			}
			fmt.Fprintln(os.Stdout, candidate.Path)
			return nil
		},
	}
	cmd.Flags().StringVar(&identity, "identity", "", "Identity of the build, or its first characters")
	storeLayerFlag(cmd, &layer, "Limit to a layer")
	return cmd
}
