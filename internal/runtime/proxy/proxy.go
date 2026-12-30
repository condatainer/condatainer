// Package proxy manages the SSH tunnel and dual-protocol proxy that give HPC
// compute nodes network access, and the transports the dashboard uses to reach a
// helper on a node.
package proxy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"log/slog"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/nodeproc"
	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/scheduler/jobscript"
	"github.com/condatainer/condatainer/internal/utils"
)

// PidFilePath returns the NFS-shared proxy PID file path (shared mode).
func PidFilePath() string {
	return filepath.Join(config.GetUserDataDir(), "proxy.pid")
}

// LocalPidFilePath returns the node-local proxy PID file path (per-job mode).
// Uses config.GetTmpDir() which respects SLURM_TMPDIR, PBS_TMPDIR, etc.
func LocalPidFilePath() string {
	return filepath.Join(config.GetTmpDir(), "proxy.pid")
}

// SockPath returns the Unix socket path for the shared-mode SSH SOCKS5 tunnel.
// Lives in a directory of its own under the state dir (same node as the daemon; not accessed by compute nodes).
func SockPath() string {
	return filepath.Join(config.GetUserStateDir(), "proxy-sock", "proxy.sock")
}

// LocalSockPath returns the Unix socket path for the per-job SSH SOCKS5 tunnel.
// Lives in a directory of its own under the node-local tmpdir.
func LocalSockPath() string {
	return filepath.Join(config.GetTmpDir(), "proxy-sock", "proxy.sock")
}

// ProxyState holds the state written to a proxy PID file.
type ProxyState struct {
	Host  string `json:"host"`
	Via   string `json:"via"`
	Port  int    `json:"port"`
	PID   int    `json:"pid"`
	Token string `json:"token"`
	// LostSince is when the connection to Via was lost, and empty while it works.
	LostSince string `json:"lost_since,omitempty"`
}

// URL is the address of the proxy, without its login. It is the form every message prints.
func (ps ProxyState) URL() string {
	return fmt.Sprintf("http://%s:%d", ps.Host, ps.Port)
}

// LoginURL is the address of the proxy with its login, for a program to read. It is never printed in a message.
func (ps ProxyState) LoginURL() string {
	return fmt.Sprintf("http://%s:%s@%s:%d", loginUser, ps.Token, ps.Host, ps.Port)
}

// newToken makes the token of one proxy start: 16 random bytes in hex.
func newToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// WritePidFileAt writes proxy state to an arbitrary PID file path as JSON, for its owner only. A reader never sees half a file.
func WritePidFileAt(path string, ps ProxyState) error {
	if err := os.MkdirAll(filepath.Dir(path), utils.PermDir); err != nil {
		return err
	}
	data, err := json.Marshal(ps)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".proxy.pid-*") // made 0600
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name()) //nolint:errcheck
	}
	return err
}

// ReadPidFileAt reads and parses a JSON proxy PID file.
func ReadPidFileAt(path string) (*ProxyState, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ps ProxyState
	if err := json.Unmarshal(data, &ps); err != nil {
		return nil, fmt.Errorf("malformed proxy PID file: %w", err)
	}
	return &ps, nil
}

// ReadPidFile reads the shared NFS proxy PID file.
func ReadPidFile() (*ProxyState, error) {
	return ReadPidFileAt(PidFilePath())
}

// ReadLocalPidFile reads the node-local per-job proxy PID file.
func ReadLocalPidFile() (*ProxyState, error) {
	return ReadPidFileAt(LocalPidFilePath())
}

// RemovePidFile removes the shared NFS proxy PID file.
func RemovePidFile() {
	os.Remove(PidFilePath()) //nolint:errcheck
}

// ProxyAlive checks if the SOCKS5 proxy is reachable at host:port.
func ProxyAlive(host string, port int) bool {
	conn, err := net.DialTimeout("tcp",
		fmt.Sprintf("%s:%d", host, port),
		500*time.Millisecond)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// FreePort asks the OS for an available TCP port on all interfaces and returns it.
func FreePort() (int, error) {
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		return 0, fmt.Errorf("cannot find a free port: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port, nil
}

// PortFree reports whether a per-job proxy can listen on port.
func PortFree(port int) bool {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return false
	}
	ln.Close()
	return true
}

// ErrNoLoginNode reports a job that does not record the login node it came from.
var ErrNoLoginNode = errors.New("the login node of this job is not known")

// ResolveViaHost resolves the SSH server to tunnel through for a per-job proxy: via when it is set, else the login node the job was submitted from.
func ResolveViaHost(via string) (string, error) {
	if via != "" {
		return via, nil
	}
	if node := jobscript.LoginNode(); node != "" {
		return node, nil
	}
	return "", ErrNoLoginNode
}

// StartOnNode runs `condatainer proxy start` on host over SSH, and passes on what it prints.
func StartOnNode(ctx context.Context, host, via string, port int) error {
	remote := utils.SelfCommand() + " proxy start"
	if utils.QuietMode {
		remote += " --quiet"
	}
	if via != "" {
		remote += " --via " + utils.ShellWord(via)
	}
	if port > 0 {
		remote += " --port " + strconv.Itoa(port)
	}
	cmd := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", host, remote)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, &exit) && exit.ExitCode() == nodeproc.ExitSSH:
		return fmt.Errorf("%w: %s", nodeproc.ErrNodeUnreachable, host)
	case err != nil:
		return fmt.Errorf("the proxy did not start on %s: %w", host, err)
	}
	return nil
}

// ProxyEnvList returns env var assignments for an http:// proxy URL, which may carry its login.
// Both http:// and socks5:// point to the same dual-protocol port.
func ProxyEnvList(httpURL string) []string {
	socks5URL := "socks5" + httpURL[4:]
	return []string{
		"http_proxy=" + httpURL,
		"https_proxy=" + httpURL,
		"HTTP_PROXY=" + httpURL,
		"HTTPS_PROXY=" + httpURL,
		"all_proxy=" + socks5URL,
		"ALL_PROXY=" + socks5URL,
		"no_proxy=localhost,127.0.0.1",
		"NO_PROXY=localhost,127.0.0.1",
	}
}

// FindJobProxy returns the per-job proxy of this node, when it runs.
func FindJobProxy() (ProxyState, bool) {
	if ps, err := ReadLocalPidFile(); err == nil && ProxyAlive(ps.Host, ps.Port) {
		return *ps, true
	}
	return ProxyState{}, false
}

// FindActiveProxy returns the proxy to use for the current job.
// Checks the local per-job PID file first, then the shared NFS PID file.
func FindActiveProxy() (ProxyState, bool) {
	// 1. Local per-job proxy (127.0.0.1:PORT — this compute node only)
	if ps, ok := FindJobProxy(); ok {
		return ps, true
	}
	// 2. Shared NFS proxy (loginNode:PORT — all compute nodes)
	if ps, err := ReadPidFile(); err == nil {
		if ProxyAlive(ps.Host, ps.Port) {
			return *ps, true
		}
		slog.Default().Warn(fmt.Sprintf("Shared proxy on %s:%d is not reachable from this node", ps.Host, ps.Port))
	}
	return ProxyState{}, false
}

var (
	jobProxyOnce sync.Once
	jobProxyURL  string
)

// GetJobProxy returns the active proxy's URL with its login, for the proxy variables of a scheduler job.
//   - Returns "", false on login nodes — they have direct internet access and need no proxy.
//   - Result is cached after the first call.
func GetJobProxy() (string, bool) {
	jobProxyOnce.Do(func() {
		if !jobenv.IsInsideJob() {
			return
		}
		if ps, ok := FindActiveProxy(); ok {
			jobProxyURL = ps.LoginURL()
		}
	})
	if jobProxyURL == "" {
		return "", false
	}
	return jobProxyURL, true
}
