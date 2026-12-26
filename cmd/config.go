package cmd

import (
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/settings"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

var (
	initLayer string // user, cnt-root, extra-root, or a custom path
	getLayer  string // target layer for config get (single-layer read)
	setLayer  string // target layer for config set/append/prepend/remove
)

// configLayersHelp names the config file of each layer, for the config subcommands that take --layer.
const configLayersHelp = `Each layer has its own config file:
  user        ~/.config/condatainer/config.yaml
  extra-root  $CNT_EXTRA_ROOT/config.yaml
  cnt-root    $CNT_ROOT/config.yaml
` + "`condatainer config paths` shows the ones on this system."

// configWriteDefault is the layer a config write goes to without -l.
const configWriteDefault = " (default: the first file that exists, else user)"

// cntRootHelp says where cnt-root is.
const cntRootHelp = `<cnt-root> is $CNT_ROOT, or the folder above the bin/ that holds condatainer.
That folder is not used if it is /, /opt, /usr, /usr/local, $HOME or ~/.local.`

// dataDirsHelp says which data directory reads and writes use.
const dataDirsHelp = `- Reads use the first match: user > extra-root > cnt-root.
- Writes use the first writable one: extra-root > cnt-root > user.`

var configCmd = &cobra.Command{
	Use:   "config",
	Short: "See and change settings",
	Long: `See and change the settings of condatainer.

Each layer has a config file and a data directory:
  layer       config file                        data directory
  user        ~/.config/condatainer/config.yaml  $SCRATCH/condatainer,
                                                 ~/.local/share/condatainer
  extra-root  $CNT_EXTRA_ROOT/config.yaml        $CNT_EXTRA_ROOT
  cnt-root    <cnt-root>/config.yaml             <cnt-root>

` + cntRootHelp + `

Settings, highest priority first:
1. Command-line flags
2. Environment variables, such as CNT_CONFIG_BUILD_NCPU for build.ncpu
3. Config files: user > extra-root > cnt-root
4. Defaults

Data directories hold overlays and helper scripts:
` + dataDirsHelp,
}

func init() {
	rootCmd.AddCommand(configCmd)
	configCmd.AddCommand(configListCmd, configGetCmd, configSetCmd, configAppendCmd, configPrependCmd, configRemoveCmd,
		configInitCmd, configPathsCmd, configHelpCmd, configCheckCmd, configSourceCmd)
}

// warnBadConfigFiles names each config file that cannot be read, whose settings do not apply.
func warnBadConfigFiles() {
	for _, bad := range config.BadFiles() {
		utils.PrintWarning("Config file ignored: %v", bad)
	}
}

func isArrayKey(key string) bool {
	k, ok := settings.Lookup(key)
	return ok && k.IsList()
}

// refuseSourcesKey exits when key is `sources`, which `config source` manages.
func refuseSourcesKey(key string) {
	if key == "sources" {
		ExitWithError("sources are managed with `condatainer config source add|move|remove`")
	}
}

// addToList puts value at the front or the end of key's list in the writable config file, moving it when it is listed already.
//   - A layer that does not set the list starts from the one it would hide, so adding a value never drops others.
func addToList(key, value string, front bool) {
	if strings.TrimSpace(value) == "" {
		ExitWithError("value cannot be empty")
	}
	value = parseArrayValue(key, value)
	moved, from := false, ""
	var started []string
	layer, err := modifyArrayConfig(key, func(cur []string, layer string) []string {
		if len(cur) == 0 {
			k, _ := settings.Lookup(key)
			started, from = config.HiddenList(k, layer)
			cur = started
		}
		moved = slices.Contains(cur, value)
		cur = slices.DeleteFunc(slices.Clone(cur), func(v string) bool { return v == value })
		if front {
			return append([]string{value}, cur...)
		}
		return append(cur, value)
	})
	if err != nil {
		ExitWithError("%v", err)
	}
	place, verb := "end", "Appended"
	if front {
		place, verb = "front", "Prepended"
	}
	if moved {
		utils.PrintMessage("Moved %s to the %s of %s (%s layer)", value, place, key, utils.StyleName(layer))
	} else {
		utils.PrintMessage("%s %s to %s (%s layer)", verb, value, key, utils.StyleName(layer))
	}
	if len(started) > 0 {
		utils.PrintMessage("Started from the %s list: %s", from, strings.Join(started, ", "))
	}
	warnHidden(key, layer)
}

// warnHidden warns when the value of key just written to layer has no effect here, since a variable or a higher layer sets the key.
func warnHidden(key, layer string) {
	config.LoadLayers()
	res, ok := settings.Resolve(key)
	k, _ := settings.Lookup(key)
	if !ok || res.Source == settings.SourceLayer && (res.Layer == layer || k.MergesLayers()) {
		return
	}
	switch res.Source {
	case settings.SourceEnv:
		utils.PrintWarning("%s sets %s, so this value is not used", res.Env, key)
	case settings.SourceLayer:
		utils.PrintWarning("The %s layer also sets %s, so this value is not used for you", res.Layer, key)
	}
}

// modifyArrayConfig applies modify to key's list in the writable config file, which it gets with the file's layer.
// It returns that layer.
func modifyArrayConfig(key string, modify func(cur []string, layer string) []string) (string, error) {
	refuseSourcesKey(key)
	if !isArrayKey(key) {
		var arrayKeys []string
		for k, isArr := range knownConfigKeys() {
			if isArr {
				arrayKeys = append(arrayKeys, k)
			}
		}
		sort.Strings(arrayKeys)
		return "", fmt.Errorf("%s is not a list; the lists are %s",
			key, strings.Join(arrayKeys, ", "))
	}
	configPath, layer, fellBackFrom, err := config.ResolveWritableConfigPathVerbose(setLayer)
	if err != nil {
		return "", err
	}
	if fellBackFrom != "" {
		utils.PrintWarning("%s config is read-only; saving to your user config instead (applies only to you).", fellBackFrom)
	}
	current := config.ReadConfigSliceKey(configPath, key)
	updated := modify(current, layer)
	if len(updated) == 0 {
		return layer, config.DeleteConfigKey(configPath, key)
	}
	return layer, config.UpdateConfigKey(configPath, key, updated)
}

// parseArrayValue validates one element of an array key and returns its stored form.
func parseArrayValue(key, value string) string {
	if k, ok := settings.Lookup(key); ok && isArrayKey(key) {
		return parseRegistered(k, value)
	}
	return value
}

// arrayKeyCompletion completes a list key, then one value for it.
func arrayKeyCompletion(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	switch len(args) {
	case 0:
		var keys []string
		for k, isArr := range knownConfigKeys() {
			if isArr {
				keys = append(keys, k)
			}
		}
		return keys, cobra.ShellCompDirectiveNoFileComp
	case 1:
		return configValueCompletion(args[0]), cobra.ShellCompDirectiveNoFileComp
	}
	return nil, cobra.ShellCompDirectiveNoFileComp
}

// configValueCompletion returns suggested values for a config key
func configValueCompletion(key string) []string {
	if k, ok := settings.Lookup(key); ok {
		return k.Suggest()
	}
	return nil
}

// knownConfigKeys maps every registered config key to whether it holds a list.
func knownConfigKeys() map[string]bool {
	out := map[string]bool{}
	for _, k := range settings.Keys() {
		out[k.Name] = k.IsList()
	}
	return out
}

// originTag names where a resolved value comes from.
func originTag(res settings.Resolution) string {
	switch res.Source {
	case settings.SourceFlag:
		return "  " + utils.StyleWarning("[flag: --"+res.Flag+"]")
	case settings.SourceEnv:
		return "  " + utils.StyleWarning("[env: "+res.Env+"]")
	case settings.SourceLayer:
		return "  " + utils.StyleSuccess("["+res.Layer+"]")
	}
	return "  " + utils.StyleDim("[default]")
}

// parseRegistered validates value for a registered key and returns the form to store.
func parseRegistered(k *settings.Key, value string) string {
	stored, err := k.Parse(value)
	if err != nil {
		utils.PrintError("Invalid value: %v", err)
		os.Exit(ExitCodeError)
	}
	if err := k.Check(stored); err != nil {
		utils.PrintError("%s: %v", k.Name, err)
		os.Exit(ExitCodeError)
	}
	if err := k.Caution(stored); err != nil {
		utils.PrintWarning("%v", err)
	}
	return stored
}

// registerSettingFlagCompletions gives every flag made from a key the key's completion values.
func registerSettingFlagCompletions(cmd *cobra.Command) {
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		k, ok := settings.FlagKey(f)
		if !ok || len(k.Suggest()) == 0 || f.NoOptDefVal != "" {
			return
		}
		values := k.Suggest()
		cmd.RegisterFlagCompletionFunc(f.Name, func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) { //nolint:errcheck
			return values, cobra.ShellCompDirectiveNoFileComp
		})
	})
}
