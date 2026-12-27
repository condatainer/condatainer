package cmd

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
	"github.com/spf13/cobra"
)

var helperConfigCmd = &cobra.Command{
	Use:   "config [flags] <name> [path|list|get <key>|set <key> <value>|remove <key>]",
	Short: "List or save a helper's defaults",
	Long: `List or save a helper's defaults.

- A default is used on every start, unless a flag gives another value.
- It can be cpu, mem, time, gpu, account, partition, a slot or a parameter.
- ` + "`helper config <name> -h`" + ` lists the keys a helper takes.`,
	Example: `  condatainer helper config code-server list
  condatainer helper config code-server set cpu 4
  condatainer helper config code-server get cpu
  condatainer helper config code-server remove cpu
  condatainer helper config rstudio-server set slot.r r/4.4`,
	Args:         cobra.MinimumNArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		refuseInsideJob(cmd)
		scriptPath, err := config.FindHelperScript(args[0])
		if err != nil {
			return helper.NotFound(args[0])
		}
		return runHelperConfig(args[0], scriptPath, args[1:])
	},
	ValidArgsFunction: completeHelperConfig,
}

func init() {
	helperConfigCmd.Flags().SetInterspersed(false)
}

// helperConfigCommands are the words that follow the helper's name.
var helperConfigCommands = []string{"path", "list", "get", "set", "remove"}

// completeHelperConfig completes the helper's name, then the command after it, then the saved keys for `remove`.
func completeHelperConfig(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) == 0 {
		return completeHelperScripts(cmd, args, toComplete)
	}
	if len(args) == 2 && (args[1] == "remove" || args[1] == "rm") {
		saved, _ := helper.LoadHelperConfig(args[0])
		return slices.Sorted(maps.Keys(saved)), cobra.ShellCompDirectiveNoFileComp
	}
	return firstArgCompletion(helperConfigCommands)(cmd, args[1:], toComplete)
}

// runHelperConfig handles: condatainer helper config <name> [list|get <key>|set <key> <val>|remove <key>|path|-h]
func runHelperConfig(name, scriptPath string, args []string) error {
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}

	// Read the header once: list, set and -h need its slots, parameters and resources.
	h, _ := helperscript.Read(scriptPath)
	h.Slots = helper.SlotsAt(h.Slots, "")
	spec := helper.ResolveHelperSpec(h)
	slots, params := h.Slots, h.Params

	switch sub {
	case "-h", "--help", "":
		keys := slices.Clone(helper.ConfigKeys)
		for _, d := range slots {
			keys = append(keys, helper.SlotConfigKey(d.Name))
		}
		for _, p := range params {
			keys = append(keys, helper.ParamConfigKey(p.Name))
		}
		// Laid out to match cobra's help format; this cannot be a real cobra
		// command because the helper name is only known at runtime.
		fmt.Printf("Show or save default settings for the %s helper.\n\n", name)
		fmt.Printf("Usage:\n  condatainer helper config %s <command>\n\n", name)
		fmt.Println("Available Commands:")
		fmt.Println("  get         Print a single saved value")
		fmt.Println("  path        Print the config file path")
		fmt.Println("  set         Save a default value")
		fmt.Println("  remove      Remove a saved default")
		fmt.Println("  list        List saved defaults")
		fmt.Printf("\nExamples:\n")
		fmt.Printf("  condatainer helper config %s list\n", name)
		fmt.Printf("  condatainer helper config %s set cpu 4\n", name)
		fmt.Printf("  condatainer helper config %s get cpu\n", name)
		fmt.Printf("\nSaveable keys: %s\n", strings.Join(keys, ", "))

	case "path":
		p := helper.HelperConfigPath(name)
		if p == "" {
			return fmt.Errorf("cannot determine config path")
		}
		fmt.Println(p)

	case "get":
		if len(args) != 2 {
			return fmt.Errorf("usage: `condatainer helper config %s get <key>`", name)
		}
		v, ok := helper.GetHelperConfigKey(name, args[1])
		if !ok {
			return fmt.Errorf("%s is not set for %s", args[1], name)
		}
		fmt.Println(v)

	case "set":
		if len(args) != 3 {
			return fmt.Errorf("usage: `condatainer helper config %s set <key> <value>`", name)
		}
		if err := helper.CheckConfigKey(h, args[1], args[2]); err != nil {
			return err
		}
		if err := helper.SetHelperConfigKey(name, args[1], args[2]); err != nil {
			return err
		}

	case "remove", "rm":
		if len(args) != 2 {
			return fmt.Errorf("usage: `condatainer helper config %s remove <key>`", name)
		}
		removed, err := helper.RemoveHelperConfigKey(name, args[1])
		if err != nil {
			return err
		}
		if !removed {
			utils.PrintWarning("%s is not set for %s", args[1], name)
			return nil
		}
		utils.PrintMessage("Removed %s from the defaults of %s", args[1], utils.StyleName(name))

	case "list", "ls", "show":
		cfg, err := helper.LoadHelperConfig(name)
		if err != nil {
			return fmt.Errorf("loading config: %w", err)
		}
		p := helper.HelperConfigPath(name)
		fmt.Printf("# %s\n", p)

		type configRow struct {
			key, def string
		}
		var rows []configRow
		// Resource rows with spec defaults.
		cpuDef, memDef, timeDef := "", "", ""
		if spec.CpusPerTask > 0 {
			cpuDef = fmt.Sprintf("%d", spec.CpusPerTask)
		}
		if mb := spec.GetMemPerNodeMB(); mb > 0 {
			memDef = units.FormatSizeInput(mb)
		}
		if spec.Time > 0 {
			timeDef = units.FormatDuration(spec.Time)
		}
		rows = append(rows,
			configRow{"cpu", cpuDef},
			configRow{"mem", memDef},
			configRow{"time", timeDef},
			configRow{"gpu", ""},
			configRow{"account", scheduler.Account()},
			configRow{"partition", scheduler.Partition()},
		)
		for _, d := range slots {
			rows = append(rows, configRow{helper.SlotConfigKey(d.Name), d.Short(d.Default)})
		}
		for _, pp := range params {
			rows = append(rows, configRow{helper.ParamConfigKey(pp.Name), pp.Default})
		}

		maxKey := 4 // len("time")
		for _, r := range rows {
			if len(r.key) > maxKey {
				maxKey = len(r.key)
			}
		}
		for _, r := range rows {
			val, ok := cfg[r.key]
			valDisp := "(not set)"
			if ok && val != "" {
				valDisp = val
			}
			defDisp := ""
			if r.def != "" {
				defDisp = utils.StyleDim(fmt.Sprintf("(default: %s)", r.def))
			}
			fmt.Printf("  %-*s  %-20s  %s\n", maxKey, r.key, valDisp, defDisp)
		}

	default:
		return fmt.Errorf("unknown config command %q", sub)
	}
	return nil
}
