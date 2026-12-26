package cmd

import (
	"context"
	"fmt"
	"os"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/settings"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var configInitCmd = &cobra.Command{
	Use:   "init",
	Args:  cobra.NoArgs,
	Short: "Create a config file with detected settings",
	Long: `Create a config file with the settings found on this system.

In a file that exists, only missing settings are added.

` + configLayersHelp + `

Without -l, the layer is cnt-root if it is writable, otherwise user.`,
	Example: `  condatainer config init
  condatainer config init -l cnt-root  # A specific layer
  condatainer config init -l r         # Same, using the shortcut`,
	SilenceUsage: true,
	Run: func(cmd *cobra.Command, args []string) {
		if config.IsInsideContainer() {
			ExitWithError("Cannot initialize config inside a container. Please run this command on the host system.")
		}
		path, layer, err := configInitTarget()
		if err != nil {
			ExitWithError("%v", err)
		}
		_, statErr := os.Stat(path)
		created := os.IsNotExist(statErr)

		// Only what can be found from this host and its sources. Everything else keeps its default until set.
		found := map[string]string{}
		for _, k := range settings.Keys() {
			if v := k.Detect(); v != "" {
				found[k.Name] = v
			}
		}
		distro, distroErr := configInitDistro(cmd.Context())
		if distro != "" {
			found["default_distro"] = distro
		}

		added, err := config.AddMissing(path, layer, found)
		if err != nil {
			ExitWithError("Failed to save config: %v", err)
		}
		switch {
		case created:
			utils.PrintMessage("Created %s (%s layer)", path, utils.StyleName(layer))
		case len(added) > 0:
			utils.PrintMessage("Added to %s (%s layer)", path, utils.StyleName(layer))
		default:
			utils.PrintMessage("Nothing to add to %s (%s layer)", path, utils.StyleName(layer))
		}
		for _, key := range added {
			utils.PrintMessage("Set %s = %s", key, found[key])
		}
		if scheduler.Bin() == "" && found["scheduler.bin"] == "" {
			utils.PrintMessage("No scheduler found")
		}
		if distroErr != nil && config.DefaultDistro() == "" {
			utils.PrintWarning("%v", distroErr)
		}
	},
}

func init() {
	layerFlag(configInitCmd, &initLayer, "Layer to create in", "")
}

// configInitTarget is the config file init writes: the layer -l names, else cnt-root when it is writable, else user.
func configInitTarget() (path, layer string, err error) {
	if initLayer != "" {
		return config.ResolveWritableConfigPath(initLayer)
	}
	if root := config.GetRootConfigPath(); root != "" {
		if utils.CanWriteToFile(root) {
			return config.ResolveWritableConfigPath("cnt-root")
		}
		utils.PrintMessage("The cnt-root layer is read-only, so the user layer is used")
	}
	return config.ResolveWritableConfigPath("user")
}

// configInitDistro is the distro the sources name. It is an error while an earlier source cannot be read, since that one may name another.
func configInitDistro(ctx context.Context) (string, error) {
	cat, err := config.OpenCatalog(ctx)
	if err != nil {
		return "", err
	}
	name, unsure, err := config.SourcesDistro(cat)
	if unsure != nil {
		return "", fmt.Errorf("default_distro is not saved, since %w", unsure)
	}
	return name, err
}
