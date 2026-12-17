package server

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"syscall"
	"time"

	"github.com/condatainer/condatainer/internal/config"
)

// ErrLaunch is a failure to bring up a worker that answers.
var ErrLaunch = errors.New("worker did not start")

const (
	// socketName is the socket file in a user's directory under the launcher's directory.
	socketName = "server.sock"
	// launchPoll is the time between two connection tests while a started worker comes up.
	launchPoll = 50 * time.Millisecond
)

var (
	// launchWait is how long Launch waits for the socket to answer.
	launchWait = 15 * time.Second
	// launchGrace is how long Launch keeps waiting after the worker it started has exited, since another worker may have won the lock.
	launchGrace = 2 * time.Second
	// workerCommand is the command that serves the socket at path.
	workerCommand = func(path string) (*exec.Cmd, error) {
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		return exec.Command(exe, "server", "worker", "--socket", path), nil
	}
)

// Launch starts the worker of the current user on dir/<user>/server.sock, unless one answers, and returns when the socket answers.
//   - The path and the user's directory are checked first, so a wrong setup is reported here.
//   - The worker runs in a session of its own with no input or output, and goes on after Launch returns.
//   - Workers started together are settled by the lock of the socket: one serves and the others exit.
func Launch(dir string) error {
	name := currentUsername()
	if name == "" {
		return fmt.Errorf("%w: the user name is unknown", ErrLaunch)
	}
	path := filepath.Join(dir, name, socketName)
	if err := checkSocketPath(path); err != nil {
		return err
	}
	if err := checkSocketDir(filepath.Dir(path)); err != nil {
		return err
	}
	if answers(path) {
		return nil
	}

	cmd, err := workerCommand(path)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrLaunch, err)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("%w: %v", ErrLaunch, err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	deadline := time.Now().Add(launchWait)
	var exitErr error
	gone := false
	for time.Now().Before(deadline) {
		if answers(path) {
			return nil
		}
		select {
		case exitErr = <-exited:
			gone = true
			exited = nil
			if until := time.Now().Add(launchGrace); until.Before(deadline) {
				deadline = until
			}
		case <-time.After(launchPoll):
		}
	}
	if answers(path) {
		return nil
	}
	if gone {
		return fmt.Errorf("%w: it exited with %v; its log is %s", ErrLaunch, exitErr, config.GetServerWorkerLogPath())
	}
	return fmt.Errorf("%w: %s does not answer after %s; its log is %s", ErrLaunch, path, launchWait, config.GetServerWorkerLogPath())
}

// answers reports whether a worker accepts a connection on the socket at path.
func answers(path string) bool {
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// currentUsername is the login name of the current user.
func currentUsername() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return os.Getenv("USER")
}
