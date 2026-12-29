package cmd

import (
	"slices"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/settings"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var configRemoveCmd = &cobra.Command{
	Use:     "remove [flags] <key> [value]",
	Aliases: []string{"rm"},
	Short:   "Remove a setting or one value of a list",
	Long: `Remove a setting from a config file, or one value of a list.

A removed setting then comes from a lower layer or its default.

` + configLayersHelp,
	Example: `  condatainer config remove host_apptainer  # The whole setting
  condatainer config remove bind /scratch   # One value of a list
  condatainer config remove bind            # The whole list`,
	Args:              cobra.RangeArgs(1, 2),
	ValidArgsFunction: arrayRemoveValueCompletion,
	SilenceUsage:      true,
	Run: func(cmd *cobra.Command, args []string) {
		key := args[0]
		refuseSourcesKey(key)
		if len(args) == 1 {
			configPath, layer, err := config.ResolveWritableConfigPath(setLayer)
			if err != nil {
				ExitWithError("%v", err)
			}
			list, old := config.ReadConfigSliceKey(configPath, key), config.ReadConfigKey(configPath, key)
			if !slices.Contains(config.ReadConfigAllKeys(configPath), strings.ToLower(key)) {
				if _, ok := settings.Lookup(key); !ok {
					refuseUnknownKey(key)
				}
				utils.PrintWarning("%s is not set in the %s layer", key, utils.StyleName(layer))
				return
			}
			if err := config.DeleteConfigKey(configPath, key); err != nil {
				ExitWithError("%v", err)
			}
			if len(list) > 0 && isArrayKey(key) {
				utils.PrintMessage("Removed %s from %s (%s layer)", strings.Join(list, ", "), key, utils.StyleName(layer))
				return
			}
			if old != "" {
				key += " = " + old
			}
			utils.PrintMessage("Removed %s (%s layer)", key, utils.StyleName(layer))
			return
		}
		// One value of a list
		value := args[1]
		removed := false
		layer, err := modifyArrayConfig(key, func(cur []string, _ string) []string {
			var out []string
			for _, v := range cur {
				if v == value {
					removed = true
					continue
				}
				out = append(out, v)
			}
			return out
		})
		if err != nil {
			ExitWithError("%v", err)
		}
		if removed {
			utils.PrintMessage("Removed %s from %s (%s layer)", value, key, utils.StyleName(layer))
		} else {
			utils.PrintWarning("%s not found in %s (%s layer)", value, key, utils.StyleName(layer))
		}
	},
}

func init() {
	layerFlag(configRemoveCmd, &setLayer, "Layer to write", configWriteDefault)
}

func arrayRemoveValueCompletion(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	loc, _ := cmd.Flags().GetString("layer")
	if len(args) == 0 {
		// Suggest only keys that are actually set in the target config file.
		if configPath, _, err := config.ResolveWritableConfigPath(loc); err == nil {
			v := config.ReadConfigAllKeys(configPath)
			if len(v) > 0 {
				sort.Strings(v)
				return v, cobra.ShellCompDirectiveNoFileComp
			}
		}
		// Fallback: all known keys
		var keys []string
		for k := range knownConfigKeys() {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return keys, cobra.ShellCompDirectiveNoFileComp
	}
	if len(args) == 1 && isArrayKey(args[0]) {
		// Suggest values present in the target config file for this list.
		if configPath, _, err := config.ResolveWritableConfigPath(loc); err == nil {
			return config.ReadConfigSliceKey(configPath, args[0]), cobra.ShellCompDirectiveNoFileComp
		}
		return effectiveList(args[0]), cobra.ShellCompDirectiveNoFileComp
	}
	return nil, cobra.ShellCompDirectiveNoFileComp
}

// effectiveList is the list a registered key holds now.
func effectiveList(key string) []string {
	res, _ := settings.Resolve(key)
	return res.List
}
