// Package nodeproc asks after and stops a background process of the user, on this node or on another over SSH.
package nodeproc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/condatainer/condatainer/internal/utils"
)

var (
	// ErrNotRunning reports a process that is gone.
	ErrNotRunning = errors.New("it is not running")
	// ErrStillRunning reports a process that did not end after it was told to.
	ErrStillRunning = errors.New("it did not stop within 10 seconds")
	// ErrNodeUnreachable reports a node that SSH could not reach, so the state of its process is not known.
	ErrNodeUnreachable = errors.New("cannot reach the node over SSH")
)

// Proc is a process that a PID file names.
type Proc struct {
	Host    string
	PID     int
	Command string // a word of its command line, which tells it from another process with the same PID
}

// The exit codes of the scripts below.
const (
	exitNotRunning   = 3
	exitStillRunning = 4
)

// ExitSSH is the exit code of ssh for a failure of its own.
const ExitSSH = 255

// OnThisNode reports whether the process belongs to this node.
func (p Proc) OnThisNode() bool {
	host, err := os.Hostname()
	return p.Host == "127.0.0.1" || (err == nil && host == p.Host)
}

// RunsHere reports whether the process runs, for one of this node.
func (p Proc) RunsHere() bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", p.PID))
	return err == nil && bytes.Contains(data, []byte(p.Command))
}

// checkScript ends with exitNotRunning unless the PID is the process.
func (p Proc) checkScript() string {
	return fmt.Sprintf("grep -qsa %s /proc/%d/cmdline || exit %d", p.Command, p.PID, exitNotRunning)
}

// Running reports whether the process runs. For another node it asks over SSH.
func (p Proc) Running(ctx context.Context) (bool, error) {
	if p.OnThisNode() {
		return p.RunsHere(), nil
	}
	err := p.runScript(ctx, p.checkScript())
	if errors.Is(err, ErrNotRunning) {
		return false, nil
	}
	return err == nil, err
}

// Stop ends the process with SIGTERM and waits up to 10 seconds for it. For another node it goes over SSH.
//   - A PID that belongs to another program is left alone, and is ErrNotRunning.
func (p Proc) Stop(ctx context.Context) error {
	return p.runScript(ctx, fmt.Sprintf(`%s
kill %d || exit 1
i=0
while [ $i -lt 50 ]; do
  kill -0 %d 2>/dev/null || exit 0
  sleep 0.2
  i=$((i+1))
done
exit %d`, p.checkScript(), p.PID, p.PID, exitStillRunning))
}

// runScript runs script with sh on the node of the process.
func (p Proc) runScript(ctx context.Context, script string) error {
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	remote := !p.OnThisNode()
	if remote {
		cmd = exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", p.Host, "sh -c "+utils.ShellQuote(script))
	}
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	said := strings.TrimSpace(string(out))
	if said == "" && err != nil {
		said = err.Error()
	}
	var exit *exec.ExitError
	switch {
	case err == nil:
		return nil
	case !errors.As(err, &exit):
		return err
	case exit.ExitCode() == exitNotRunning:
		return ErrNotRunning
	case exit.ExitCode() == exitStillRunning:
		return ErrStillRunning
	case remote && exit.ExitCode() == ExitSSH:
		return fmt.Errorf("%w: %s", ErrNodeUnreachable, said)
	}
	return errors.New(said)
}
