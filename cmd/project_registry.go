package cmd

import (
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

func newProjectRegistryCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "registry",
		Short: "Publish the project's overlays to a registry",
		Long: `Show the registry this project publishes to.

A registry is a server that stores overlays, such as ghcr.io.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(_ *cobra.Command, _ []string) error {
			root, err := projectRoot(true)
			if err != nil {
				return err
			}
			l, err := lock.Load(root)
			if err != nil {
				return err
			}
			if l.OCI.Empty() {
				utils.PrintMessage("No registry is recorded. Set one with `condatainer project registry set <registry>/<owner>/<repo>`.")
				return nil
			}
			utils.PrintMessage("push     %s", l.OCI.Push)
			utils.PrintMessage("audience %s", audienceOrDefault(l.OCI.Audience))
			if l.Source != "" {
				utils.PrintMessage("source   %s", l.Source)
			}
			return nil
		},
	}
	cmd.AddCommand(newProjectRegistrySetCmd(), newProjectRegistryUnsetCmd(), newProjectRegistryPushCmd(), newProjectRegistryGCCmd())
	return cmd
}
