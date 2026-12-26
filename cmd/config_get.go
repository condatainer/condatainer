package cmd

import (
	"fmt"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/settings"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var configGetCmd = &cobra.Command{
	Use:   "get [flags] <key>",
	Short: "Get a configuration value",
	Long: `Get a configuration value.

- Without -l, it returns the effective value (environment and every layer).

` + configLayersHelp,
	Example: `  condatainer config get host_apptainer
  condatainer config get build.ncpu
  condatainer config get sources
  condatainer config get sources -l cnt-root  # Only that layer's file`,
	Args:              cobra.ExactArgs(1),
	ValidArgsFunction: configKeysCompletion,
	SilenceUsage:      true,
	Run: func(cmd *cobra.Command, args []string) {
		key := args[0]
		if key == "sources" {
			printSourcesKey()
			return
		}

		// Layer-specific read
		if getLayer != "" {
			configPath, _, err := config.ResolveReadableConfigPath(getLayer)
			if err != nil {
				ExitWithError("%v", err)
			}
			if err := config.CheckConfigFile(configPath); err != nil {
				ExitWithError("%v", err)
			}
			if _, ok := settings.Lookup(key); !ok && !slices.Contains(config.ReadConfigAllKeys(configPath), strings.ToLower(key)) {
				refuseUnknownKey(key)
			}
			if isArrayKey(key) {
				for _, v := range config.ReadConfigSliceKey(configPath, key) {
					fmt.Println(v)
				}
			} else {
				fmt.Println(config.ReadConfigKey(configPath, key))
			}
			return
		}

		// Merged effective value: env > layers in priority order > default
		if res, ok := settings.Resolve(key); ok {
			printEffective(res)
			return
		}
		if k, a, ok := settings.LookupAlias(key); ok {
			utils.PrintNote("%s", a.RenameMessage())
			res, _ := settings.Resolve(k.Name)
			printEffective(res)
			return
		}
		refuseUnknownKey(key)
	},
}

func init() {
	layerFlag(configGetCmd, &getLayer, "Read only this layer", "")
}

// configKeysCompletion completes one config key.
func configKeysCompletion(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var keys []string
	for k := range knownConfigKeys() {
		keys = append(keys, k)
	}
	return keys, cobra.ShellCompDirectiveNoFileComp
}

// printEffective prints the effective value of a registered key, one line per list element.
func printEffective(res settings.Resolution) {
	if k, _ := settings.Lookup(res.Key); k != nil && k.IsList() {
		for _, v := range res.List {
			fmt.Println(v)
		}
		return
	}
	fmt.Println(res.Value)
}
