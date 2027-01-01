package cmd

import (
	"fmt"
	"os"
	"strings"

	condapkg "github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/shell"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

// reactivateShell and hookShell are the --shell overrides for `condatainer env
// reactivate` and `condatainer env hook`; empty means detect the calling shell.
var (
	reactivateShell string
	hookShell       string
)

var envCmd = &cobra.Command{
	Use:   "env",
	Short: "Manage the Conda environment of the mounted overlay",
	Long: `Manage the Conda packages of the overlay mounted in the current container.

- These commands run only inside a CondaTainer container.
- Enter a writable container first:
    condatainer exec -w -o env.img bash
    condatainer e env.img
- Inside it, mm is a shortcut for these commands in bash.
- For mm in zsh and fish, run ` + "`condatainer shell init`" + ` on the host.`,
}

// What an env command needs, as its help says it.
const (
	needsEnv         = "Works only inside a container with an environment overlay."
	needsWritableEnv = "Works only inside a container with a writable environment overlay."
)

func init() {
	rootCmd.AddCommand(envCmd)

	installCmd := newMicromambaCommand("install [flags] <package>...", "Install packages into the environment", needsWritableEnv, runEnvInstall)
	installCmd.Example = `  condatainer env install samtools bcftools
  condatainer env install 'python>=3.12' -c conda-forge
  condatainer env install -f environment.yml`
	installCmd.Flags().StringP("channel", "c", "", "Channel to install from (repeatable)")
	installCmd.Flags().StringP("file", "f", "", "Install the packages listed in a file")
	addChangeFlags(installCmd)

	updateCmd := newMicromambaCommand("update [flags] [package]...", "Update installed packages", needsWritableEnv, runEnvMutation("update"))
	updateCmd.Example = `  condatainer env update samtools
  condatainer env update --all`
	updateCmd.Flags().BoolP("all", "a", false, "Update every package")
	addChangeFlags(updateCmd)

	removeCmd := withRmAlias(newMicromambaCommand("remove [flags] <package>...", "Remove installed packages", needsWritableEnv, runEnvMutation("remove")))
	removeCmd.Example = `  condatainer env remove samtools`
	addChangeFlags(removeCmd)

	listCmd := newMicromambaCommand("list [flags] [regex]", "List installed packages", needsEnv, runEnvRead("list"))
	listCmd.Example = `  condatainer env list
  condatainer env list '^r-'   # Names that start with r-
  condatainer env list -f zlib`
	listCmd.Flags().BoolP("full-name", "f", false, "Match the whole package name")
	listCmd.Flags().Bool("json", false, "Print the list as JSON")

	exportCmd := envStructuredCommand("export [flags]", "Print the package list of the environment", needsEnv, cobra.NoArgs, runEnvExport)
	exportCmd.Long += `

- The list has the packages from Conda and from pip.
- With packages from pip, the explicit list (-e) is only for condatainer.
  Give conda and micromamba the environment.yml.`
	exportCmd.Example = `  condatainer env export > environment.yml
  condatainer env export --from-history
  condatainer env export -e > packages.txt`
	addExportFormatFlags(exportCmd)

	// Search needs a writable overlay so its repodata cache lands in the overlay's own pkgs.
	searchCmd := newMicromambaCommand("search [flags] <package>", "Search the channels for a package", needsWritableEnv, runEnvMutation("search"))
	searchCmd.Example = `  condatainer env search samtools
  condatainer env search 'samtools>=1.20'`
	searchCmd.Flags().StringP("channel", "c", "", "Channel to search (repeatable)")

	cleanCmd := newMicromambaCommand("clean [flags]", "Clean the package caches", needsWritableEnv, runEnvMutation("clean"))
	cleanCmd.Example = `  condatainer env clean --all`
	cleanCmd.Flags().BoolP("all", "a", false, "Remove the cached index, tarballs and unused packages")
	cleanCmd.Flags().BoolP("yes", "y", false, "Do not ask")

	for _, c := range []*cobra.Command{installCmd, updateCmd, removeCmd, listCmd, exportCmd, searchCmd, cleanCmd} {
		hideGlobalFlags(c)
		envCmd.AddCommand(c)
	}

	channelsCmd := &cobra.Command{Use: "channels", Short: "Manage the environment's Conda channels"}
	channelsCmd.AddCommand(
		envStructuredCommand("list", "List the channels, highest priority first", needsEnv, cobra.NoArgs, runEnvChannelsList),
		envStructuredCommand("append [flags] <channel>", "Add a channel with the lowest priority", needsWritableEnv, cobra.ExactArgs(1), runEnvChannelsAppend),
		envStructuredCommand("prepend [flags] <channel>", "Add a channel with the highest priority", needsWritableEnv, cobra.ExactArgs(1), runEnvChannelsPrepend),
		withRmAlias(envStructuredCommand("remove [flags] <channel>", "Remove a channel", needsWritableEnv, cobra.ExactArgs(1), runEnvChannelsRemove)),
	)
	envCmd.AddCommand(channelsCmd)

	pinCmd := &cobra.Command{Use: "pin", Short: "Keep packages at a chosen version"}
	pinCmd.AddCommand(
		envStructuredCommand("list", "List the pinned packages", needsEnv, cobra.NoArgs, runEnvPinList),
		envStructuredCommand("add [flags] <spec>", "Pin a package; a bare name pins the installed version", needsWritableEnv, cobra.ExactArgs(1), runEnvPinAdd),
		withRmAlias(envStructuredCommand("remove [flags] <package>", "Unpin a package", needsWritableEnv, cobra.ExactArgs(1), runEnvPinRemove)),
	)
	envCmd.AddCommand(pinCmd)

	reactivateCmd := envStructuredCommand("reactivate",
		"Print a shell snippet that reruns the activation scripts", needsEnv,
		cobra.NoArgs, runEnvReactivate)
	choiceFlag(reactivateCmd, &reactivateShell, "shell", "", shell.Choices, "Shell to write for", " (default: detected)")
	envCmd.AddCommand(reactivateCmd)

	hookCmd := envStructuredCommand("hook",
		"Print the mm shell function and its completion", "Prints nothing without an environment overlay.",
		cobra.NoArgs, runEnvHook)
	hookCmd.Hidden = true
	choiceFlag(hookCmd, &hookShell, "shell", "", shell.Choices, "Shell to write for", " (default: detected)")
	envCmd.AddCommand(hookCmd)
}

// hideGlobalFlags keeps condatainer's global flags out of the completion of a micromamba command, which reads its own flags. One that cmd declares itself stays.
func hideGlobalFlags(cmd *cobra.Command) {
	for _, name := range []string{"debug", "quiet", "yes"} {
		if cmd.Flags().Lookup(name) == nil {
			cmd.Flags().Bool(name, false, "")
			_ = cmd.Flags().MarkHidden(name)
		}
	}
}

// withRmAlias lets a remove command also be typed as rm.
func withRmAlias(c *cobra.Command) *cobra.Command {
	c.Aliases = []string{"rm"}
	return c
}

// envStructuredCommand returns a command of CondaTainer's own. Its help adds needs, what the command works on, to short.
func envStructuredCommand(use, short, needs string, args cobra.PositionalArgs, run envRunFunc) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Long: short + ".\n\n" + needs, Args: args, RunE: run, SilenceUsage: true}
}

type envRunFunc func(*cobra.Command, []string) error

// newMicromambaCommand returns a command that passes its arguments to micromamba as they were typed.
//   - Its flags are declared for the help and the completion only. Micromamba reads them.
//   - A call for help is answered here, so it needs no container and no environment.
func newMicromambaCommand(use, short, needs string, run envRunFunc) *cobra.Command {
	return &cobra.Command{
		Use:                use,
		Short:              short,
		Long:               short + ".\n\n" + needs,
		DisableFlagParsing: true,
		SilenceUsage:       true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if asksForHelp(args) {
				printMicromambaHelp(cmd)
				return nil
			}
			if err := refuseOtherEnvironment(cmd, args); err != nil {
				return err
			}
			return run(cmd, args)
		},
	}
}

const (
	mountedEnvOnly = "the command works on the environment of this container"
	ownSettings    = "the environment has its own settings"
)

// refusedOptions are the micromamba options that name another environment or other settings, each with why it is refused.
var refusedOptions = map[string]string{
	"--prefix":          mountedEnvOnly,
	"--name":            mountedEnvOnly,
	"--root-prefix":     mountedEnvOnly,
	"--relocate-prefix": mountedEnvOnly,
	"--rc-file":         ownSettings,
	"--no-rc":           ownSettings,
}

// refusedShort are the short forms of refusedOptions. The -p of clean is --packages, so clean has none.
var refusedShort = map[rune]string{'p': "--prefix", 'n': "--name", 'r': "--root-prefix"}

// refuseOtherEnvironment refuses args that hold one of refusedOptions before a "--".
//   - Short flags may be joined, as in -yp. The letters after one that takes a value are its value.
func refuseOtherEnvironment(cmd *cobra.Command, args []string) error {
	for _, arg := range args {
		if arg == "--" {
			return nil
		}
		if strings.HasPrefix(arg, "--") {
			name, _, _ := strings.Cut(arg, "=")
			if why := refusedOptions[name]; why != "" {
				return fmt.Errorf("%s cannot be used here: %s", name, why)
			}
			continue
		}
		if !strings.HasPrefix(arg, "-") || cmd.Name() == "clean" {
			continue
		}
		for _, letter := range arg[1:] {
			if name := refusedShort[letter]; name != "" {
				return fmt.Errorf("-%c (%s) cannot be used here: %s", letter, name, refusedOptions[name])
			}
			if f := cmd.Flags().ShorthandLookup(string(letter)); f != nil && f.NoOptDefVal == "" {
				break
			}
		}
	}
	return nil
}

// addChangeFlags declares the flags of the commands that change the installed packages.
func addChangeFlags(cmd *cobra.Command) {
	cmd.Flags().Bool("dry-run", false, "Show what would change, and change nothing")
	cmd.Flags().BoolP("yes", "y", false, "Do not ask")
}

// asksForHelp reports whether args hold -h or --help before a "--".
func asksForHelp(args []string) bool {
	for _, arg := range args {
		switch arg {
		case "-h", "--help":
			return true
		case "--":
			return false
		}
	}
	return false
}

// printMicromambaHelp prints the help of cmd without the global flags, which micromamba does not all take.
func printMicromambaHelp(cmd *cobra.Command) {
	cmd.InitDefaultHelpFlag()
	fmt.Fprintf(cmd.OutOrStdout(), "%s\n\nUsage:\n  %s\n\nExamples:\n%s\n\nFlags:\n%s",
		cmd.Long, cmd.UseLine(), cmd.Example, cmd.LocalNonPersistentFlags().FlagUsages())
}

func envIO(cmd *cobra.Command) condapkg.IO {
	return condapkg.IO{Stdin: os.Stdin, Stdout: cmd.OutOrStdout(), Stderr: cmd.ErrOrStderr()}
}

func runEnvInstall(cmd *cobra.Command, args []string) error {
	env, err := condapkg.ResolveInstallEnvironment()
	if err != nil {
		return err
	}
	return env.Install(cmd.Context(), args, envIO(cmd))
}

func runEnvMutation(operation ...string) envRunFunc {
	return func(cmd *cobra.Command, args []string) error {
		env, err := condapkg.ResolveEnvironment(true)
		if err != nil {
			return err
		}
		commandArgs := append([]string{}, operation...)
		commandArgs = append(commandArgs, args...)
		return env.Run(cmd.Context(), envIO(cmd), commandArgs...)
	}
}

func runEnvRead(operation ...string) envRunFunc {
	return func(cmd *cobra.Command, args []string) error {
		env, err := condapkg.ResolveEnvironment(false)
		if err != nil {
			return err
		}
		commandArgs := append([]string{}, operation...)
		commandArgs = append(commandArgs, args...)
		return env.Run(cmd.Context(), envIO(cmd), commandArgs...)
	}
}

// runEnvExport prints the list of the mounted environment, as overlay export writes it from the image.
func runEnvExport(cmd *cobra.Command, _ []string) error {
	env, err := condapkg.ResolveEnvironment(false)
	if err != nil {
		return err
	}
	record, err := condapkg.ReadEnvironment(os.DirFS(env.Root))
	if err != nil {
		return err
	}
	format := exportFormatOf(cmd)
	list, err := format.write(record)
	if err != nil {
		return err
	}
	_, err = cmd.OutOrStdout().Write(format.finish(list))
	return err
}

func runEnvChannelsList(cmd *cobra.Command, _ []string) error {
	env, err := condapkg.ResolveEnvironment(false)
	if err != nil {
		return err
	}
	channels, err := condapkg.ReadChannels(env.CondarcPath)
	if err != nil {
		return err
	}
	if len(channels) == 0 {
		utils.PrintMessage("No channels are configured")
		return nil
	}
	for _, channel := range channels {
		fmt.Fprintln(cmd.OutOrStdout(), channel)
	}
	return nil
}

func runEnvChannelsAppend(cmd *cobra.Command, args []string) error {
	return changeChannels(cmd, args[0], false, false)
}

func runEnvChannelsPrepend(cmd *cobra.Command, args []string) error {
	return changeChannels(cmd, args[0], true, false)
}

func runEnvChannelsRemove(cmd *cobra.Command, args []string) error {
	return changeChannels(cmd, args[0], false, true)
}

func changeChannels(cmd *cobra.Command, channel string, prepend, remove bool) error {
	env, err := condapkg.ResolveEnvironment(true)
	if err != nil {
		return err
	}
	change := condapkg.ChannelAppend
	if remove {
		change = condapkg.ChannelRemove
	} else if prepend {
		change = condapkg.ChannelPrepend
	}
	found, err := env.ChangeChannel(channel, change)
	if err != nil {
		return err
	}
	switch {
	case remove:
		fmt.Fprintf(cmd.OutOrStdout(), "Removed channel: %s\n", channel)
	case found:
		fmt.Fprintf(cmd.OutOrStdout(), "Moved channel: %s\n", channel)
	default:
		fmt.Fprintf(cmd.OutOrStdout(), "Added channel: %s\n", channel)
	}
	return nil
}

func runEnvPinList(cmd *cobra.Command, _ []string) error {
	env, err := condapkg.ResolveEnvironment(false)
	if err != nil {
		return err
	}
	pins, err := condapkg.ReadPins(env.PinnedPath)
	if err != nil {
		return err
	}
	if len(pins) == 0 {
		utils.PrintMessage("No packages are pinned")
		return nil
	}
	for _, pin := range pins {
		fmt.Fprintln(cmd.OutOrStdout(), pin)
	}
	return nil
}

func runEnvPinAdd(cmd *cobra.Command, args []string) error {
	env, err := condapkg.ResolveEnvironment(true)
	if err != nil {
		return err
	}
	spec, err := env.Pin(args[0])
	if err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Pinned: %s\n", spec)
	return nil
}

func runEnvPinRemove(cmd *cobra.Command, args []string) error {
	env, err := condapkg.ResolveEnvironment(true)
	if err != nil {
		return err
	}
	if err := env.Unpin(args[0]); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Unpinned: %s\n", args[0])
	return nil
}

// runEnvHook prints the mm function and its completion, or nothing outside a container with an environment mounted.
func runEnvHook(cmd *cobra.Command, _ []string) error {
	fmt.Fprint(cmd.OutOrStdout(), condapkg.MMHook(resolveShell(hookShell)))
	return nil
}

func runEnvReactivate(cmd *cobra.Command, _ []string) error {
	env, err := condapkg.ResolveEnvironment(false)
	if err != nil {
		return err
	}
	fmt.Fprint(cmd.OutOrStdout(), condapkg.ReactivateScript(env.Root, resolveShell(reactivateShell)))
	return nil
}

// resolveShell honors an explicit --shell value, else detects the calling shell as completionCmd does: the parent process via /proc, falling back to $SHELL.
//   - The parent is what runs the eval, which $SHELL alone may not name.
//   - It defaults to bash rather than failing: a wrong line is a no-op for zsh and only a problem for fish.
func resolveShell(flag string) condapkg.Shell {
	if flag != "" {
		return condapkg.Shell(flag)
	}
	if detected, err := detectCompletionShell(); err == nil {
		return condapkg.Shell(detected)
	}
	return condapkg.ShellBash
}
