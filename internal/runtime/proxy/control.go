package proxy

import (
	"context"
	"os"

	"github.com/condatainer/condatainer/internal/nodeproc"
)

// daemonCommand is the hidden command a proxy runs as, which tells its process from another with the same PID.
const daemonCommand = "_proxy_daemon"

func (ps ProxyState) proc() nodeproc.Proc {
	return nodeproc.Proc{Host: ps.Host, PID: ps.PID, Command: daemonCommand}
}

// OnThisNode reports whether the proxy runs on this node.
func (ps ProxyState) OnThisNode() bool { return ps.proc().OnThisNode() }

// Running reports whether the process of the proxy runs. For another node it asks over SSH.
func (ps ProxyState) Running(ctx context.Context) (bool, error) { return ps.proc().Running(ctx) }

// Stop ends the proxy and waits for it. For another node it goes over SSH.
func (ps ProxyState) Stop(ctx context.Context) error { return ps.proc().Stop(ctx) }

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
