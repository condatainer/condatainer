// Package proxy manages the SSH tunnel and dual-protocol proxy that give HPC
// compute nodes network access, and the transports the dashboard uses to reach a
// helper on a node.
package proxy

import (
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
	"strings"
	"sync"
	"time"

	"log/slog"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/scheduler"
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

// WritePidFileAt writes proxy state to an arbitrary PID file path as JSON.
func WritePidFileAt(path string, ps ProxyState) error {
	if err := os.MkdirAll(filepath.Dir(path), utils.PermDir); err != nil {
		return err
	}
	data, err := json.Marshal(ps)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0600)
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
		return 0, fmt.Errorf("failed to find free port: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port, nil
}

// ResolveViaHost resolves the SSH server to tunnel through for a per-job proxy.
//   - The --via value wins, then the login node the job was submitted from.
//   - It is an error when neither is known.
func ResolveViaHost(flagVia string) (string, error) {
	if flagVia != "" {
		return flagVia, nil
	}
	if node := scheduler.LoginNode(); node != "" {
		return node, nil
	}
	return "", errors.New("cannot determine login node: use --via to specify the SSH server to tunnel through")
}

// StartOnNode SSHes to host and runs "condatainer proxy start" there (delegation).
//   - Passes --via and --port if set.
//   - Waits up to 10s for the NFS PID file to appear.
func StartOnNode(host, via string, port int) error {
	args := []string{
		host,
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=10",
		utils.SelfCommand(), "proxy", "start",
	}
	if via != "" {
		args = append(args, "--via", via)
	}
	if port > 0 {
		args = append(args, "--port", strconv.Itoa(port))
	}
	out, err := exec.Command("ssh", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to start proxy on %s: %w\n%s", host, err, strings.TrimSpace(string(out)))
	}
	// Wait up to 10s for NFS PID file to appear (NFS flush lag)
	for range 20 {
		if _, err := ReadPidFile(); err == nil {
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return fmt.Errorf("proxy started on %s but PID file not yet visible — NFS lag?", host)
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

// FindActiveProxy returns the proxy to use for the current job.
// Checks the local per-job PID file first, then the shared NFS PID file.
func FindActiveProxy() (ProxyState, bool) {
	// 1. Local per-job proxy (127.0.0.1:PORT — this compute node only)
	if ps, err := ReadLocalPidFile(); err == nil && ProxyAlive(ps.Host, ps.Port) {
		return *ps, true
	}
	// 2. Shared NFS proxy (loginNode:PORT — all compute nodes)
	if ps, err := ReadPidFile(); err == nil {
		if ProxyAlive(ps.Host, ps.Port) {
			return *ps, true
		}
		slog.Default().Warn("Shared proxy is unreachable", "host", ps.Host, "port", ps.Port)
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
		if !scheduler.IsInsideJob() {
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
