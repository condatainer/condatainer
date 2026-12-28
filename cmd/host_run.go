package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/runtime/hostrun"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var (
	hostRunOn    string
	hostRunStdin bool
)

var hostRunCmd = &cobra.Command{
	Use:   "host-run [flags] <command> [args...]",
	Short: "Run a command on the host from a container",
	Long: `Run a command on the host from a container.

How the command runs:
- It has your full user and group identity on the host.
- It starts in the current directory, which must exist on the host.
- It runs directly, not through a shell.

Input and output:
- Without --stdin the command reads nothing.
- Its output and exit code come back.

Where:
- --on login is the node the job was submitted from.
- The host_run.launch setting decides which containers have host-run.`,
	Example: `  condatainer host-run squeue --me
  condatainer host-run --on login sbatch job.sh
  condatainer host-run --stdin sbatch < job.sh
  condatainer host-run bash -c 'squeue | head'  # A pipe on the host`,
	Args:         cobra.MinimumNArgs(1),
	SilenceUsage: true,
	RunE:         runHostRun,
}

func init() {
	rootCmd.AddCommand(hostRunCmd)
	hostRunCmd.Flags().StringVar(&hostRunOn, "on", "", "Node: localhost, login or a name (default: host_run.on)")
	hostRunCmd.Flags().BoolVar(&hostRunStdin, "stdin", false, "Send standard input, up to 1 MiB")
	hostRunCmd.Flags().SetInterspersed(false) // Stop flag parsing at the command; its own flags are its own
}

func runHostRun(cmd *cobra.Command, args []string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	call := hostrun.Call{
		Sock:   os.Getenv(hostrun.EnvSock),
		Argv:   args,
		Cwd:    cwd,
		On:     hostRunOn,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
	}
	if hostRunStdin {
		call.Stdin = os.Stdin
	}
	code, err := call.Run(cmd.Context())
	if err != nil {
		return err
	}
	if code != 0 {
		os.Exit(code)
	}
	return nil
}

// hostRunCall sends a call to the host through host-run. Tests replace it.
var hostRunCall = func(ctx context.Context, call hostrun.Call) (int, error) { return call.Run(ctx) }

// callerExecutable is self, the path of this binary, for a command sent as "condatainer", so the host runs the
// binary that was typed. It is "" for the copy bound into a container, which is the host's own executable.
func callerExecutable(argv []string, self string) string {
	if len(argv) == 0 || argv[0] != "condatainer" {
		return ""
	}
	if !filepath.IsAbs(self) || self == container.BoundExecPath {
		return ""
	}
	return self
}

// runOnHost runs argv on the host through host-run, from the current directory, and exits with its exit code.
//   - Output comes back on the streams it was written to.
//   - what names the command or option that asked for it, in the error.
func runOnHost(ctx context.Context, argv []string, on, what string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	code, err := hostRunCall(ctx, hostrun.Call{
		Sock:   os.Getenv(hostrun.EnvSock),
		Argv:   argv,
		Cwd:    cwd,
		On:     on,
		Exe:    callerExecutable(argv, utils.SelfPath()),
		Stdout: os.Stdout,
		Stderr: os.Stderr,
	})
	if err != nil {
		return fmt.Errorf("cannot run %s on the host: %w", what, err)
	}
	if code != 0 {
		os.Exit(code)
	}
	return nil
}
