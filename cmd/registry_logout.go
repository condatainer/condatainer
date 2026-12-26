package cmd

import (
	"errors"
	"fmt"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/credential"
	"github.com/condatainer/condatainer/internal/registry"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

func newRegistryLogoutCommand(opts *registryOptions) *cobra.Command {
	logout := &cobra.Command{
		Use:   "logout [flags] <host>[/<owner>/<repo>]",
		Short: "Remove a saved registry login",
		Long: `Remove a saved registry login.

- Give the same host or repository as at login. ` + "`registry list`" + ` shows them.
- ` + "`condatainer config source remove`" + ` removes a source's token.`,
		Example: `  condatainer registry logout ghcr.io
  condatainer registry logout ghcr.io/my-lab/rnaseq`,
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			layer := opts.layer
			if err := registry.Logout(cmd.Context(), args[0], layer); err != nil {
				if name := sourceHolding(registry.TrimBaseScheme(args[0]), layer); errors.Is(err, credential.ErrNotStored) && name != "" {
					return fmt.Errorf("%s in the %s layer is the registry token of source %s; remove it with `condatainer config source remove %s`",
						registry.TrimBaseScheme(args[0]), utils.StyleName(layer), name, name)
				}
				return err
			}
			reportDone(cmd, "Logged out of", registry.TrimBaseScheme(args[0])+" ("+layer+" layer)")
			return nil
		},
	}
	opts.layer = string(config.LayerUser)
	layerFlag(logout, &opts.layer, "Layer to remove from", "")
	return logout
}

// sourceHolding names the source whose registry token is stored under key in
// layer, or "".
func sourceHolding(key, layer string) string {
	stored, err := registryCredentials()
	if err != nil {
		return ""
	}
	for _, c := range stored {
		if c.Source != "" && c.Key == key && c.Layer == layer {
			return c.Source
		}
	}
	return ""
}
