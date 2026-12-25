package cmd

import (
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/cmd/internal/ui"
	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/runtime/apptainer"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/runtime/exec"
	"github.com/condatainer/condatainer/internal/runtime/hostrun"
	"github.com/condatainer/condatainer/internal/runtime/usage"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/spf13/cobra"
)

type execCommand struct {
	cobra.Command
}

var execFlags CommonFlags
var execGpuRequested bool
var execActivation string
var execProjectDir string
var execStopGrace int
var execLaunchKind string
var execUsage bool

var execCmd = &execCommand{
	Command: cobra.Command{
		Use:          "exec [flags] [command...]",
		Short:        "Run a command with overlays",
		SilenceUsage: true,
		Long: `Run a command in a container with the overlays you name.
With no command, it starts bash.

Each -o takes one of these:
  samtools/1.22  An installed overlay; samtools takes the newest version
  ./env.img      An overlay file (.sqf, .img or .sif)

- Flags go before the command. What follows the command belongs to it.
- .img overlays are read-only. -w makes them writable.
- With no OS overlay, the container uses <default_distro>/base.
- In a project, names use the versions the project pins.
- Other flags go to Apptainer. Write a value with =, as in --home=/custom.`,
		Example: `  condatainer exec -o samtools/1.22 samtools view file.bam
  condatainer exec -o samtools/1.22 -o bcftools/1.22  # Start bash with both
  condatainer exec -w -o env.img                      # Change env.img
  condatainer exec --env THREADS=4 -o samtools/1.22 bash sort.sh
  condatainer exec --home=/custom -o samtools/1.22    # An Apptainer flag`,
		RunE: runExec,
	},
}

func init() {
	rootCmd.AddCommand(&execCmd.Command)

	// Register common flags
	RegisterCommonFlags(&execCmd.Command, &execFlags)
	execCmd.Flags().BoolVar(&execGpuRequested, "load-gpu", false, "Make the host GPU available even if autoload_gpu is off")
	execActivation = string(container.ActivationAll)
	choiceFlag(&execCmd.Command, &execActivation, "activation", "", container.ActivationModes, "Which activate.d scripts to source before the command", "")
	execCmd.Flags().IntVar(&execStopGrace, "stop-grace", 0, "Seconds the container gets to exit after this process is told to stop")
	execCmd.Flags().MarkHidden("stop-grace") //nolint:errcheck
	execCmd.Flags().StringVar(&execLaunchKind, "launch-kind", "", "Launch kind for host-run (set by helpers)")
	execCmd.Flags().MarkHidden("launch-kind") //nolint:errcheck
	execCmd.Flags().BoolVar(&execUsage, usage.Flag, false, "Print the wall time, CPU time and peak memory the command used")
	RegisterProjectFlags(&execCmd.Command, &execProjectDir)

	// For 'exec': use default file completion for positional args
	execCmd.ValidArgsFunction = func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return nil, cobra.ShellCompDirectiveDefault
	}
}

func runExec(cmd *cobra.Command, args []string) error {
	if execHelpRequested(args) {
		return cmd.Help()
	}
	if err := applyProjectFlag(execProjectDir); err != nil {
		return err
	}
	if err := checkFlagEnv(execFlags.EnvSettings); err != nil {
		return err
	}
	binds, err := flagBinds(execFlags.BindPaths)
	if err != nil {
		return err
	}

	// Parse arguments - treat all positional args as commands
	commandFinal, apptainerFlags := ParseCommandArgs(cmd)

	// Use overlays from -o flag
	overlayFinal := execFlags.Overlays

	// Prepare command and determine if prompt should be hidden
	commandFinal, hidePrompt := PrepareCommandAndHidePrompt(commandFinal)

	overlayFinal, err = projectOverlays(cmd.Context(), overlayFinal)
	if err != nil {
		return err
	}
	if err := holdPairedSnapshot(cmd.Context(), overlayFinal, true); err != nil {
		return err
	}
	resolvedOverlays, err := container.ResolveOverlayPaths(overlayFinal)
	if err != nil {
		return err
	}

	baseImageResolved, err := ensureRootBaseImage(cmd.Context(), resolvedOverlays)
	if err != nil {
		return err
	}

	options := exec.Options{
		Overlays:       resolvedOverlays,
		Command:        commandFinal,
		WritableImg:    execFlags.WritableImg, // Default false, unless -w specified
		EnvSettings:    append(jobCpuEnv(), execFlags.EnvSettings...),
		BindPaths:      append(configBinds(), binds...),
		ApptainerFlags: apptainerFlags, // Pass through unknown flags
		Fakeroot:       execFlags.Fakeroot,
		BaseImage:      baseImageResolved,
		HidePrompt:     hidePrompt,
		GpuRequested:   execGpuRequested,
		Activation:     container.ActivationMode(execActivation),
		StopGrace:      time.Duration(execStopGrace) * time.Second,
		HostRun:        execHostRunKind(),
	}

	plan, err := exec.Prepare(cmd.Context(), options)
	if err != nil {
		return err
	}
	ui.RenderExecPlan(plan)
	configureUsage()
	if err := exec.RunPrepared(cmd.Context(), plan, exec.IO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(cmd.Context().Err(), context.Canceled) {
			return nil
		}
		// Propagate exit code from container command
		if appErr, ok := err.(*apptainer.ApptainerError); ok {
			if code := appErr.ExitCode(); code >= 0 {
				exit(code)
			}
		}
		return err
	}
	return nil
}

// execHostRunKind is the launch kind of this exec: a helper's wrapper names itself, any other is a typed exec.
// configureUsage sets up the usage line for this exec.
//   - A helper's exec always prints it and writes it to the run's events, which the dashboard keeps in the run's history.
func configureUsage() {
	kind := ""
	if execLaunchKind == hostrun.KindHelper {
		kind = usage.KindHelper
		if id := os.Getenv("CNT_HELPER_ID"); id != "" {
			usage.OnFinish(func(r usage.Result) {
				_ = helper.AppendEvent(id, helper.StateEvent{Type: "usage", Usage: &helper.UsageStats{
					WallSecs: int64(r.Wall.Seconds()), CPUSecs: int64(r.CPU.Seconds()), PeakMemMB: r.PeakMB}})
			})
		}
	}
	usage.Configure(kind, execUsage)
	usage.Worked()
}

func execHostRunKind() string {
	if execLaunchKind == hostrun.KindHelper {
		return hostrun.KindHelper
	}
	return hostrun.KindExec
}

// markExecCommand puts -- before the command of an exec command line, so cobra reads no flag of the command.
//   - Without it, cobra takes the word after an Apptainer flag with no value (--nv samtools) as the value of that flag.
//   - args are the arguments of condatainer. Those of another subcommand, or with a typed --, are returned as they are.
func markExecCommand(args []string) []string {
	sub := slices.IndexFunc(args, func(arg string) bool { return !strings.HasPrefix(arg, "-") })
	if sub < 0 || args[sub] != execCmd.Name() {
		return args
	}
	start, _ := commandStart(flagTokens(&execCmd.Command), args[sub+1:])
	start += sub + 1
	if start == len(args) || slices.Contains(args[:start], "--") {
		return args
	}
	return slices.Insert(slices.Clone(args), start, "--")
}

func execHelpRequested(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "--help", "-h":
		return true
	default:
		return false
	}
}

// jobCpuEnv is NCPU, the CPUs of the one-rank job this process runs in, for exec and e.
//   - A job with more than one rank has none, and neither has a process outside a job.
func jobCpuEnv() []string {
	if scheduler.InMultiRankJob() {
		return nil
	}
	job := scheduler.CurrentJobResources()
	if job == nil || job.CpusPerTask == 0 {
		return nil
	}
	return []string{"NCPU=" + strconv.Itoa(job.CpusPerTask)}
}
