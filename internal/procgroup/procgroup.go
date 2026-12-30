// Package procgroup runs a command in a process group of its own and stops everything the command started.
package procgroup

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// StepGrace is how long a build step has to end after a stop. Its work is thrown away.
const StepGrace = 5 * time.Second

// RunStep runs a build step and stops all it started when its context ends.
//   - At a terminal the step stays in the terminal's group, which a typed interrupt goes to.
//   - cmd must come from exec.CommandContext.
func RunStep(cmd *exec.Cmd) error {
	if HasTerminal() {
		return cmd.Run()
	}
	return Run(cmd, StepGrace)
}

// Run runs cmd in a process group of its own. When the context of cmd ends, the group gets SIGTERM, and SIGKILL after grace.
//   - It returns once no process of the group is left.
//   - A command that ends by itself is not waited for further.
//   - cmd must come from exec.CommandContext. One that starts a session has a group already.
func Run(cmd *exec.Cmd, grace time.Duration) error {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = !cmd.SysProcAttr.Setsid
	var kill *time.Timer
	cmd.Cancel = func() error {
		_ = Adopt() // without it, Wait returns early and the last kill ends what is left
		kill = Stop(cmd.Process.Pid, grace)
		return nil
	}
	err := cmd.Run()
	if kill != nil {
		Wait(cmd.Process.Pid)
		kill.Stop()
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return err
}

// Adopt makes a program that outlives the one that started it a child of this process, which can then wait for it.
func Adopt() error {
	return unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0)
}

// Stop sends SIGTERM to the process group of pid, and SIGKILL after grace unless the returned timer is stopped.
//   - The whole group gets it, since a shell passes none on to the programs it started.
func Stop(pid int, grace time.Duration) *time.Timer {
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	return time.AfterFunc(grace, func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
}

// Wait returns once this process has no child left in the process group of pid.
//   - The process pid itself must have been waited for.
func Wait(pid int) {
	for {
		if _, err := syscall.Wait4(-pid, nil, 0, nil); err != nil && !errors.Is(err, syscall.EINTR) {
			return
		}
	}
}

// HasTerminal reports whether this process has a terminal, also while it runs in the background there. Tests replace it.
//   - At one, a command stays in the group that a typed interrupt goes to, and it may be brought to the foreground later.
var HasTerminal = func() bool {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	_ = tty.Close()
	return true
}
