// Package procgroup runs a command in a process group of its own and stops everything the command started.
package procgroup

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"
	"unsafe"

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

// Collect waits for each child of this process that ends, until the returned function is called. An adopted program would stay a zombie without it.
//   - The child except is left to the caller, which needs its exit code. It must have been started.
//   - Any other child is taken from whoever waits for it, so start none meanwhile.
func Collect(except int) (stop func()) {
	ended := make(chan os.Signal, 1)
	signal.Notify(ended, syscall.SIGCHLD)
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			collectEnded(except)
			select {
			case <-ended:
			case <-quit:
				return
			}
		}
	}()
	return func() {
		signal.Stop(ended)
		close(quit)
		<-done
	}
}

// collectEnded waits for the children that have ended, up to the child except.
func collectEnded(except int) {
	for {
		var info unix.Siginfo
		err := unix.Waitid(unix.P_ALL, 0, &info, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		// The kernel puts the PID after the four fields that Siginfo names. It is 0 when no child has ended.
		pid := int((*[5]int32)(unsafe.Pointer(&info))[4])
		if err != nil || pid == 0 || pid == except {
			return
		}
		_, _ = syscall.Wait4(pid, nil, syscall.WNOHANG, nil)
	}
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
