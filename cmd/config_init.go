package cmd

import (
	"context"
	"fmt"
	"os"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var configInitCmd = &cobra.Command{
	Use:   "init",
	Args:  cobra.NoArgs,
	Short: "Create a config file",
	Long: `Create a config file with the default distro that your sources name.

In a file that exists, only missing settings are added.

` + configLayersHelp,
	Example: `  condatainer config init
  condatainer config init -l cnt-root  # For everyone who uses this install`,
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

		found := map[string]string{}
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
		if sched, err := scheduler.Find(); err == nil {
			utils.PrintMessage("Found %s: %s", sched.GetType(), sched.GetBinary())
		} else {
			utils.PrintMessage("No scheduler to submit jobs to: %v", err)
		}
		if distroErr != nil && config.DefaultDistro() == "" {
			utils.PrintWarning("%v", distroErr)
		}
	},
}

func init() {
	layerFlag(configInitCmd, &initLayer, "Layer to create in", " (default: cnt-root if writable, else user)")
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
