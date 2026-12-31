package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/condatainer/condatainer/cmd/internal/clilog"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/runtime/apptainer"
	execpkg "github.com/condatainer/condatainer/internal/runtime/exec"
	"github.com/condatainer/condatainer/internal/runtime/proxy"
	"github.com/condatainer/condatainer/internal/runtime/usage"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/command"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/toolpath"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var (
	debugMode bool
	quietMode bool
	yesMode   bool
)

// needsNoContainer reports whether cmd, or a group it belongs to, runs no container and expands no name, so it needs neither an apptainer nor a default_distro. A search of recipes reads names under the distro, and one of Conda packages does not.
func needsNoContainer(cmd *cobra.Command) bool {
	return cmd == searchCmd && searchConda || belongsTo(cmd, updateCmd, selfUpdateCmd, schedulerCmd, proxyCmd,
		overlayInspectCmd, overlayCheckCmd, chownCmd, resizeCmd)
}

// isLightweightCommand reports whether cmd, or a group it belongs to, reads nothing of this machine's build, scheduler or Apptainer setup.
//   - Environment management and host-run run inside the container, the shell setup runs from an rc file before any configuration exists, and the source commands read the files of a source.
func isLightweightCommand(cmd *cobra.Command) bool {
	return belongsTo(cmd, envCmd, hostRunCmd, shellCmd, sourceCmd)
}

// belongsTo reports whether cmd is one of groups or below one of them.
func belongsTo(cmd *cobra.Command, groups ...*cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		if slices.Contains(groups, c) {
			return true
		}
	}
	return false
}

// applyJobProxy puts the proxy of the scheduler job this process runs in into its environment.
//   - The proxy commands are left out: they start, ask after and stop the proxy, and a daemon must not route through its own.
func applyJobProxy(cmd *cobra.Command) {
	if !belongsTo(cmd, proxyCmd) && !strings.HasPrefix(cmd.Name(), "_proxy") {
		proxy.ApplyJobEnv()
	}
}

// isInternalCommand reports whether cmd, or a group it belongs to, is named with a leading underscore.
func isInternalCommand(cmd *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		if strings.HasPrefix(c.Name(), "_") {
			return true
		}
	}
	return false
}

var rootCmd = &cobra.Command{
	Use:           "condatainer",
	Short:         "Pack tools, data and Conda environments into modular images and run them on HPC.",
	Version:       config.Version,
	SilenceErrors: true,
	SilenceUsage:  true, // for every command: an error is not buried under its help

	PersistentPreRun: func(cmd *cobra.Command, args []string) {
		// Skip initialization entirely for completion script generation
		// (no config needed, and any stdout output corrupts the script)
		cmdName := cmd.Name()
		if cmdName == "completion" || cmdName == "_gen_reference" {
			return
		}

		// For __complete requests (tab-completion), suppress stdout messages
		// so they don't corrupt completion results
		isCompleteRequest := cmdName == "__complete" || cmdName == "__completeNoDesc"
		if isCompleteRequest {
			utils.QuietMode = true
		}

		// These run with only command IO and cancellation, none of the host
		// build, scheduler, Apptainer, or persisted-config initialization below.
		if isLightweightCommand(cmd) {
			initializeLightweightCommand(cmd)
			applyJobProxy(cmd)
			return
		}

		exe, err := os.Executable()
		if err != nil {
			ExitWithError("Failed to determine executable path: %v", err)
		}

		// Step 1: Load defaults (paths, directories, etc.)
		config.LoadDefaults(exe)

		// Step 2: Read the config files. `config check` lists the bad ones itself.
		config.LoadLayers()
		if !isCompleteRequest && cmd != configCheckCmd {
			warnBadConfigFiles()
		}

		// Step 3: Load config values into Global (with runtime detection fallback)
		config.LoadSources()

		// Step 4: Replace HOME when home_override is set
		config.ApplyHomeOverride()

		// Step 4b: Inside a job, the job's proxy is the process's own, before any client is made
		applyJobProxy(cmd)

		// Warn if the host_apptainer cannot be run, or no apptainer is selected: no
		// host_apptainer and none installed in libexec. Skipped inside a container, where none is reachable, and for all
		// `config` commands so users can inspect and repair config without
		// seeing contradictory warnings.
		isConfigCommand := strings.HasPrefix(cmd.CommandPath(), "condatainer config")
		noContainer := needsNoContainer(cmd)
		warnApptainer := !isCompleteRequest && !isConfigCommand && !noContainer && !config.IsInsideContainer()
		if bad := toolpath.InvalidHostApptainer(); bad != "" && warnApptainer {
			utils.PrintWarning("The host_apptainer setting %q is not usable.", bad)
			utils.PrintHint("Fix the path, or run `condatainer config remove host_apptainer`.")
		} else if _, source := apptainer.Selected(); warnApptainer && source == "" {
			utils.PrintWarning("Apptainer not accessible.")
			utils.PrintHint("Run `condatainer update --libexec`, or set host_apptainer.")
		}

		// Step 5: Apply command-line flags (highest priority)
		if debugMode {
			utils.DebugMode = true
			utils.PrintDebug("Debug mode enabled")
			utils.PrintDebug("CondaTainer Version: %s", config.Version)
			utils.PrintDebug("Executable: %s", exe)
			if base, err := config.GetBaseImage(); err == nil {
				utils.PrintDebug("Base Image: %s", base)
			} else {
				utils.PrintDebug("Base Image: %v", err)
			}
			if path, source := apptainer.Selected(); source != "" {
				utils.PrintDebug("Apptainer Binary: %s (%s)", path, source)
			} else {
				utils.PrintDebug("Apptainer Binary: none (set host_apptainer, or run `condatainer update --libexec`)")
			}
		}

		if quietMode {
			utils.QuietMode = true
			utils.PrintDebug("Quiet mode enabled (suppressing verbose messages)")
		}

		if yesMode {
			utils.YesMode = true
			utils.PrintDebug("Yes mode enabled (automatically answering yes to prompts)")
		}

		// Route all slog output (both context-based and slog.Default()) through
		// the CLI's utils.Print* functions so internal packages produce the
		// familiar [CNT] output instead of the raw "2006/01/02 INFO ..." format.
		cliHandler := slog.New(clilog.New())
		slog.SetDefault(cliHandler)
		cmd.SetContext(logging.WithLogger(cmd.Context(), cliHandler))
		cmd.SetContext(execpkg.WithIO(cmd.Context(), execpkg.IO{
			Stdin:  os.Stdin,
			Stdout: os.Stdout,
			Stderr: os.Stderr,
		}))

		// Everything past config management, the registry and the commands that
		// need no container expands bare names against the default distro; without
		// one there is nothing to run. The registry takes full names only.
		isRegistryCommand := strings.HasPrefix(cmd.CommandPath(), "condatainer registry")
		if !isCompleteRequest && !isConfigCommand && !isRegistryCommand && !noContainer && cmdName != "help" && !isInternalCommand(cmd) {
			if err := ensureDefaultDistro(cmd.Context()); err != nil {
				ExitWithError("%v", err)
			}
		}

		// Step 7: Apply resource defaults from config
		command.Timeout = scheduler.CommandTimeout()

		// Step 8: Initialize scheduler if job submission is enabled
		if scheduler.Enabled() {
			schedType, err := scheduler.Init()
			if err == nil && schedType != model.SchedulerUnknown {
				utils.PrintDebug("Scheduler initialized: %s (%s)", schedType, scheduler.ActiveScheduler().Bin())
			} else if err != nil {
				utils.PrintDebug("Scheduler not available: %v", err)
			}
		}

	},
}

// ensureDefaultDistro takes the default distro from the sources when none is configured, and says so once.
func ensureDefaultDistro(ctx context.Context) error {
	if config.DefaultDistro() != "" {
		return nil
	}
	cat, err := config.OpenCatalog(ctx)
	if err != nil {
		return err
	}
	distro, err := config.EnsureDefaultDistro(cat)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		return err
	case distro.Unsaved != nil:
		utils.PrintWarning("Default distro %s is used for this run only: %v", distro.Name, distro.Unsaved)
	default:
		utils.PrintMessage("Default distro set to %s (%s layer)", distro.Name, utils.StyleName(distro.Layer))
	}
	return nil
}

func sourceHandleCompletion(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	seen := make(map[string]bool)
	if flag := cmd.Flags().Lookup("source"); flag != nil {
		if values, err := cmd.Flags().GetStringArray("source"); err == nil {
			for _, value := range values {
				seen[value] = true
			}
		}
	}
	var out []string
	for _, source := range config.Global.Sources {
		if !seen[source.Name] && strings.HasPrefix(source.Name, toComplete) {
			out = append(out, source.Name)
		}
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

// interruptContext is cancelled by an interrupt or a termination signal, with context.Canceled as its cause.
//   - signal.NotifyContext records an error of its own, which net/http returns and no errors.Is(err, context.Canceled) matches.
func interruptContext(parent context.Context) (context.Context, context.CancelFunc) {
	notified, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	ctx, cancel := context.WithCancel(parent)
	context.AfterFunc(notified, cancel)
	return ctx, func() {
		cancel()
		stop()
	}
}

func Execute() {
	ctx, cancel := interruptContext(context.Background())
	defer cancel()

	// End an in-place progress line on interrupt, so what follows starts on a
	// fresh line instead of on the same one as the "^C" echo. Routed through the
	// handler rather than writing a newline here: it knows whether a line is
	// actually open, where an unconditional newline leaves a blank one behind
	// whenever a log record follows and closes the line itself.
	interruptCh := make(chan os.Signal, 1)
	signal.Notify(interruptCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(interruptCh)
	go func() {
		if _, ok := <-interruptCh; ok {
			clilog.EndProgressLine()
		}
	}()

	rejectUnknownSubcommands(rootCmd)
	usage.Watch(ctx)
	rootCmd.SetArgs(markExecCommand(os.Args[1:]))
	if cmd, err := rootCmd.ExecuteContextC(ctx); err != nil {
		err = usageError(cmd, err)
		// Cobra's automatic error printing is silenced. For Apptainer errors
		// print only the captured output (trimmed) and exit with non-zero
		// status. For other errors, print the default error string.
		// Ctrl+C or timeout: ^C on the terminal is feedback enough.
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			exit(ExitCodeError)
		}
		if ae, ok := err.(*apptainer.ApptainerError); ok {
			out := strings.TrimSpace(ae.Output)
			if out != "" {
				fmt.Fprintln(os.Stderr, out)
			}
			exit(ExitCodeError)
		}
		if exitErr, ok := err.(interface{ ExitCode() int }); ok {
			if code := exitErr.ExitCode(); code >= 0 {
				exit(code)
			}
		}
		ExitWithError("%v", err)
	}
	usage.Finish()
}

// helpOnlyAnnotation marks a group whose only action is to print its help. Its usage has no line of its own, only its subcommands.
const helpOnlyAnnotation = "help-only"

// rejectUnknownSubcommands makes every group below root with no action of its
// own print its help when called bare and fail on an unknown subcommand. Cobra
// checks arguments only on a command that runs, so such a group would otherwise
// print its help for a typo and exit 0.
func rejectUnknownSubcommands(cmd *cobra.Command) {
	for _, sub := range cmd.Commands() {
		if sub.HasSubCommands() && !sub.Runnable() {
			sub.Args = cobra.NoArgs
			sub.SilenceUsage = true
			if sub.Annotations == nil {
				sub.Annotations = map[string]string{}
			}
			sub.Annotations[helpOnlyAnnotation] = "true"
			sub.RunE = func(c *cobra.Command, _ []string) error { return c.Help() }
		}
		rejectUnknownSubcommands(sub)
	}
}

func initializeLightweightCommand(cmd *cobra.Command) {
	if debugMode {
		utils.DebugMode = true
	}
	if quietMode {
		utils.QuietMode = true
	}
	if yesMode {
		utils.YesMode = true
	}
	cliHandler := slog.New(clilog.New())
	slog.SetDefault(cliHandler)
	cmd.SetContext(logging.WithLogger(cmd.Context(), cliHandler))
	cmd.SetContext(execpkg.WithIO(cmd.Context(), execpkg.IO{
		Stdin:  os.Stdin,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
	}))
}

func init() {
	// Subcommands are attached to rootCmd in their respective init() functions
	rootCmd.PersistentFlags().BoolVar(&debugMode, "debug", false, "Enable debug mode with verbose output")
	rootCmd.PersistentFlags().BoolVarP(&quietMode, "quiet", "q", false, "Suppress messages (warnings/errors are still shown)")
	rootCmd.PersistentFlags().BoolVarP(&yesMode, "yes", "y", false, "Automatically answer yes to all prompts")

	// Hide the help command from completions (use -h/--help instead)
	rootCmd.SetHelpCommand(&cobra.Command{Hidden: true})
}
