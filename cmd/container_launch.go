package cmd

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"

	"github.com/condatainer/condatainer/internal/runtime/apptainer"
	"github.com/condatainer/condatainer/internal/runtime/exec"
	"golang.org/x/sys/unix"
)

// launchContainer runs a prepared container on the process's own streams, and ends the process with the exit code of a command that fails.
//   - With no terminal, as in a job, the command is supervised, so a stop also reaches what the command started.
//   - It returns nil for a command that exits 0, also after a signal stopped it.
//   - A returned error is a container that did not run.
func launchContainer(ctx context.Context, plan *exec.Plan) error {
	ctx, stop := containerContext(ctx)
	defer stop()
	if !hasTerminal() {
		plan.Supervise()
	}
	err := exec.RunPrepared(ctx, plan, exec.IO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr})
	var failure *apptainer.ApptainerError
	if !errors.As(err, &failure) {
		return err
	}
	if errors.Is(failure, context.Canceled) {
		return nil // stopped, and it exited 0
	}
	if code := failure.ExitCode(); code >= 0 {
		exit(code)
	}
	return err
}

// containerContext is the context a container runs under. A termination signal cancels it.
//   - An interrupt typed at the terminal does not: the terminal sends it to the command too, which decides what it means.
//   - Any other interrupt cancels it, since it may have reached this process alone.
//   - A parent that is already cancelled stays cancelled.
func containerContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	if parent.Err() != nil {
		cancel()
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case s := <-signals:
				if s != os.Interrupt || !inForeground() {
					cancel()
				}
			}
		}
	}()
	return ctx, func() {
		signal.Stop(signals)
		cancel()
	}
}

// hasTerminal reports whether this process has a terminal, also while it runs in the background there.
//   - At one, the command stays in the group that a typed interrupt goes to, and it may be brought to the foreground later.
func hasTerminal() bool {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	_ = tty.Close()
	return true
}

// inForeground reports whether this process is in the group its terminal sends a typed interrupt to. Tests replace it.
var inForeground = func() bool {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	defer tty.Close() //nolint:errcheck
	group, err := unix.IoctlGetInt(int(tty.Fd()), unix.TIOCGPGRP)
	return err == nil && group == unix.Getpgrp()
}
