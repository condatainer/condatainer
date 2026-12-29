package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	runtimeexec "github.com/condatainer/condatainer/internal/runtime/exec"
	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"
)

var superviseCmd = &cobra.Command{
	Use:          runtimeexec.SuperviseCommand + " <command> [args...]",
	Hidden:       true,
	Short:        "Run a command in a container, and pass a stop on to what it started (internal)",
	Args:         cobra.MinimumNArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		return supervise(cmd.Context(), args, runtimeexec.SuperviseGrace)
	},
}

func init() {
	// The flags of the command it runs are not its own.
	superviseCmd.Flags().SetInterspersed(false)
	rootCmd.AddCommand(superviseCmd)
}

// supervise runs a command in a process group of its own and returns its exit code as an appExitError.
//   - It is the first process of the container, which closes when that one ends.
//   - When ctx ends, the whole group gets SIGTERM, since a shell passes none on to the programs it started.
//   - It then returns once every process of the group has ended. What is left after grace is killed.
//   - A command that ends by itself is not waited for further.
func supervise(ctx context.Context, command []string, grace time.Duration) error {
	// A program that outlives its shell becomes a child of this process, which can then wait for it.
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("becoming the parent of the command's processes: %w", err)
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = scriptEnv, os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	err := cmd.Start()
	if errors.Is(err, exec.ErrNotFound) {
		fmt.Fprintf(os.Stderr, "%s: command not found in the container\n", command[0])
		return appExitError(127) // as a shell exits
	}
	if err != nil {
		return fmt.Errorf("starting the command: %w", err)
	}
	group := -cmd.Process.Pid
	app := &gateApp{cmd: cmd, exited: make(chan struct{})}
	go func() {
		_ = cmd.Wait() // the result is read from ProcessState
		close(app.exited)
	}()

	select {
	case <-app.exited:
		return app.result()
	case <-ctx.Done():
	}
	_ = syscall.Kill(group, syscall.SIGTERM)
	kill := time.AfterFunc(grace, func() { _ = syscall.Kill(group, syscall.SIGKILL) })
	defer kill.Stop()
	err = app.result()
	for {
		if _, waitErr := syscall.Wait4(group, nil, 0, nil); waitErr != nil && !errors.Is(waitErr, syscall.EINTR) {
			return err // no process of the group is left
		}
	}
}
