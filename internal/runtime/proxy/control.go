package proxy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/condatainer/condatainer/internal/utils"
)

var (
	// ErrNotRunning reports a proxy whose process is gone.
	ErrNotRunning = errors.New("the proxy is not running")
	// ErrStillRunning reports a proxy that did not end after it was told to.
	ErrStillRunning = errors.New("the proxy did not stop")
	// ErrNodeUnreachable reports a node that SSH could not reach, so the state of its proxy is not known.
	ErrNodeUnreachable = errors.New("cannot reach the node over SSH")
)

// daemonCommand is the hidden command a proxy runs as, which tells its process from another with the same PID.
const daemonCommand = "_proxy_daemon"

// The exit codes of the scripts below. ssh itself exits 255.
const (
	exitNotRunning   = 3
	exitStillRunning = 4
	exitSSH          = 255
)

// OnThisNode reports whether the proxy runs on this node.
func (ps ProxyState) OnThisNode() bool {
	host, err := os.Hostname()
	return ps.Host == "127.0.0.1" || (err == nil && host == ps.Host)
}

// checkScript ends with exitNotRunning unless the PID is a proxy.
func (ps ProxyState) checkScript() string {
	return fmt.Sprintf("grep -qsa %s /proc/%d/cmdline || exit %d", daemonCommand, ps.PID, exitNotRunning)
}

// Running reports whether the process of the proxy runs. For another node it asks over SSH.
func (ps ProxyState) Running(ctx context.Context) (bool, error) {
	err := ps.runScript(ctx, ps.checkScript())
	if errors.Is(err, ErrNotRunning) {
		return false, nil
	}
	return err == nil, err
}

// Stop ends the proxy and waits up to 10 seconds for it. For another node it goes over SSH.
//   - A PID that is no longer a proxy is left alone, and is ErrNotRunning.
func (ps ProxyState) Stop(ctx context.Context) error {
	return ps.runScript(ctx, fmt.Sprintf(`%s
kill %d || exit 1
i=0
while [ $i -lt 50 ]; do
  kill -0 %d 2>/dev/null || exit 0
  sleep 0.2
  i=$((i+1))
done
exit %d`, ps.checkScript(), ps.PID, ps.PID, exitStillRunning))
}

// runScript runs script with sh on the node of the proxy.
func (ps ProxyState) runScript(ctx context.Context, script string) error {
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	remote := !ps.OnThisNode()
	if remote {
		cmd = exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", ps.Host, "sh -c "+utils.ShellQuote(script))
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
	case remote && exit.ExitCode() == exitSSH:
		return fmt.Errorf("%w: %s", ErrNodeUnreachable, said)
	}
	return errors.New(said)
}

// removeOwnPidFile removes the PID file at path when it still names the proxy of this process.
// One started after it may have written its own.
func removeOwnPidFile(path, host string) {
	if ownPidFile(path, host) {
		os.Remove(path) //nolint:errcheck
	}
}

// ownPidFile reports whether the PID file at path names the proxy of this process.
func ownPidFile(path, host string) bool {
	ps, err := ReadPidFileAt(path)
	return err == nil && ps.PID == os.Getpid() && ps.Host == host
}
