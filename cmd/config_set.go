package cmd

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/settings"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var configSetCmd = &cobra.Command{
	Use:   "set [flags] <key> <value>...",
	Short: "Change a setting",
	Long: `Change a setting and save it to a config file.

- A list takes one or more values, which replace the whole list.
- A time or memory is saved with its unit: build.time 4 saves 4h.

Values:
- Time: 4 (hours), 1.5, 12:30, 12:30:15, 1-12:00:00, 2h30m, 90m
- Memory: 16 (GiB), 1.5G, 512M, 2T

` + configLayersHelp,
	Example: `  condatainer config set host_apptainer /usr/bin/apptainer
  condatainer config set build.ncpu 8
  condatainer config set build.time 4
  condatainer config set scheduler.submit_job false
  condatainer config set scheduler.exclude_nodes node1 node2`,
	Args:              cobra.MinimumNArgs(2),
	ValidArgsFunction: configSetKeysCompletion,
	SilenceUsage:      true,
	Run: func(cmd *cobra.Command, args []string) {
		key := args[0]
		values := args[1:]
		for _, v := range values {
			if strings.TrimSpace(v) == "" {
				ExitWithError("value cannot be empty")
			}
		}

		refuseSourcesKey(key)
		if k, ok := settings.Lookup(key); ok {
			if !isArrayKey(key) && len(values) > 1 {
				ExitWithError("'%s' takes one value", key)
			}
			for i := range values {
				values[i] = parseRegistered(k, values[i])
			}
			values = uniqueValues(values)
		} else {
			refuseUnknownKey(key)
		}

		// A default distro must name a recipe that some source actually provides.
		value := values[0]
		if key == "default_distro" {
			if err := checkRecipeExists(cmd.Context(), value+"/base"); err != nil {
				ExitWithError("%v", err)
			}
		}

		configPath, layerType, fellBackFrom, err := config.ResolveWritableConfigPathVerbose(setLayer)
		if err != nil {
			ExitWithError("%v", err)
		}
		if fellBackFrom != "" {
			utils.PrintWarning("%s config is read-only; saving to your user config instead (applies only to you).", fellBackFrom)
		}
		var stored any = value
		var replaced string
		if isArrayKey(key) {
			stored = values
			replaced = strings.Join(config.ReadConfigSliceKey(configPath, key), ", ")
			value = strings.Join(values, ", ")
		} else {
			replaced = config.ReadConfigKey(configPath, key)
		}
		if err := config.UpdateConfigKey(configPath, key, stored); err != nil {
			ExitWithError("Failed to save config: %v", err)
		}

		utils.PrintMessage("Set %s = %s (%s layer)", key, value, utils.StyleName(layerType))
		if replaced != "" && replaced != value {
			utils.PrintMessage("Replaced %s", replaced)
		}
		warnHidden(key, layerType)
	},
}

func init() {
	layerFlag(configSetCmd, &setLayer, "Layer to write", configWriteDefault)
}

// configSetKeysCompletion completes a key, then its value. A list key takes several values, each offered once.
func configSetKeysCompletion(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) == 0 {
		return configKeysCompletion(cmd, args, toComplete)
	}
	key, given := args[0], args[1:]
	if len(given) > 0 && !isArrayKey(key) {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	values := slices.DeleteFunc(configValueCompletion(key), func(value string) bool { return slices.Contains(given, value) })
	return values, cobra.ShellCompDirectiveNoFileComp
}

// uniqueValues is values with each one kept where it first stands.
func uniqueValues(values []string) []string {
	var out []string
	for _, v := range values {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// checkRecipeExists is an error when no source has the recipe, and names a source that cannot be read, since it may have it.
func checkRecipeExists(ctx context.Context, name string) error {
	cat, err := config.OpenCatalog(ctx)
	if err != nil {
		return err
	}
	_, found, err := cat.Lookup(ctx, name)
	if err != nil || found {
		return err
	}
	for _, s := range cat {
		if s.Err != nil {
			return fmt.Errorf("cannot check for the recipe %s: %w", name, config.SourceUnread(s, s.Err))
		}
	}
	return fmt.Errorf("no recipe %s in any configured source", name)
}

// refuseUnknownKey exits for a key that no setting has, naming the new one of a renamed key.
func refuseUnknownKey(key string) {
	if !refuseOldName(key) {
		utils.PrintError("Unknown config key: %s", key)
		utils.PrintHint("`condatainer config help` lists the keys")
	}
	os.Exit(ExitCodeError)
}

// refuseOldName prints why a renamed or removed key cannot be used and reports whether it was one.
func refuseOldName(key string) bool {
	if k, a, ok := settings.LookupAlias(key); ok {
		utils.PrintError("%s was renamed to %s", a.Old, k.Name)
		return true
	}
	if r, ok := settings.LookupRetired(key); ok {
		utils.PrintError("%s", r.Text())
		return true
	}
	return false
}
