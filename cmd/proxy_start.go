package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"

	"github.com/condatainer/condatainer/internal/runtime/hostrun"
	"github.com/condatainer/condatainer/internal/runtime/proxy"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var proxyStartCmd = &cobra.Command{
	Use:          "start",
	Args:         cobra.NoArgs,
	Short:        "Start the proxy",
	Long:         `Start a SOCKS5 proxy so compute-node jobs reach the internet via the login node.`,
	SilenceUsage: true,
	RunE:         runProxyStart,
}

// proxy start flags
var (
	proxyStartHost string
	proxyStartVia  string
	proxyStartPort int
)

func init() {
	proxyStartCmd.Flags().StringVar(&proxyStartHost, "host", "", "Run the proxy on this login node (over SSH if it is not the current one)")
	proxyStartCmd.Flags().StringVar(&proxyStartVia, "via", "", "SSH server to tunnel through (default: this node; in a job, its login node)")
	proxyStartCmd.Flags().IntVarP(&proxyStartPort, "port", "p", 0, "Port to listen on (default: a free port)")
}

var (
	errProxyNoScheduler = errors.New("no scheduler found; the proxy is for the jobs of a cluster")
	errProxyHostInJob   = errors.New("--host starts a proxy on a login node, and cannot be used inside a job")
)

func runProxyStart(cmd *cobra.Command, _ []string) error {
	switch {
	case runInsideContainer():
		// The proxy of a job belongs on the job's own node, whatever host_run.on says.
		argv := append([]string{"condatainer", "proxy", "start"}, flagArgv(cmd.Flags(), nil)...)
		return runOnHost(cmd.Context(), argv, hostrun.OnLocalhost, "proxy start")
	case scheduler.ActiveScheduler() == nil:
		return errProxyNoScheduler
	case !scheduler.ActiveScheduler().IsInsideJob():
		return startSharedProxy(cmd.Context())
	case proxyStartHost != "":
		return errProxyHostInJob
	}
	return startJobProxy()
}

// startSharedProxy starts the proxy that every job can use, on this login node or on the one of --host.
func startSharedProxy(ctx context.Context) error {
	here, _ := os.Hostname()
	if proxyStartHost != "" && proxyStartHost != here {
		return proxy.StartOnNode(ctx, proxyStartHost, proxyStartVia, proxyStartPort)
	}
	if ps, err := proxy.ReadPidFile(); err == nil {
		if proxy.ProxyAlive(ps.Host, ps.Port) {
			utils.PrintMessage("Proxy already running on %s:%d (PID %d)", ps.Host, ps.Port, ps.PID)
			return nil
		}
		// A port may be blocked from this node, so its process is asked too.
		running, err := ps.Running(ctx)
		if err != nil {
			return proxyUnknown(ps, err)
		}
		if running {
			return fmt.Errorf("the proxy on %s (PID %d) runs, but port %d does not answer from this node; stop it first", ps.Host, ps.PID, ps.Port)
		}
		proxy.RemovePidFile()
	}
	port, err := proxyPort()
	if err != nil {
		return err
	}
	return startProxyDaemon(cmp.Or(proxyStartVia, here), port, false, false)
}

// proxyUnknown says that the state of a proxy on another node cannot be read, and what to do when that node is gone.
func proxyUnknown(ps *proxy.ProxyState, err error) error {
	return fmt.Errorf("the proxy on %s may still run: %w\nIf that node is gone, remove %s", ps.Host, err, proxy.PidFilePath())
}

// startJobProxy starts the proxy of this job alone, unless one is active already.
//   - When the proxy variables name a per-job proxy that ended, the new one takes its port and login, so running programs reach it.
//     A shared proxy does not stand in for it, since those programs do not know its address.
//   - A taken port, or another --port, gives the new proxy an address and a login of its own.
func startJobProxy() error {
	oldPort, _, reuse := proxy.JobLogin()
	ps, active := proxy.FindJobProxy()
	if !active && !reuse {
		ps, active = proxy.FindActiveProxy()
	}
	if active {
		utils.PrintMessage("Proxy already active: %s", ps.URL())
		return nil
	}
	via, err := proxy.ResolveViaHost(proxyStartVia)
	if errors.Is(err, proxy.ErrNoLoginNode) {
		return fmt.Errorf("%w; name one with --via", err)
	}
	if err != nil {
		return err
	}
	if reuse && (proxyStartPort == 0 || proxyStartPort == oldPort) && proxy.PortFree(oldPort) {
		return startProxyDaemon(via, oldPort, true, true)
	}
	port, err := proxyPort()
	if err != nil {
		return err
	}
	if err := startProxyDaemon(via, port, true, false); err != nil {
		return err
	}
	if reuse {
		utils.PrintWarning("Running programs still use the old address, on port %d", oldPort)
		utils.PrintMessage("For this shell, run: source <(condatainer proxy export)")
	}
	return nil
}

// proxyPort is --port, else a free one.
func proxyPort() (int, error) {
	if proxyStartPort != 0 {
		return proxyStartPort, nil
	}
	return proxy.FreePort()
}

// startProxyDaemon forks the proxy daemon and waits for it to signal readiness.
// The daemon reports back via a pipe: proxy.ReadyReport, or why it did not start.
// localOnly=false: shared mode (0.0.0.0, NFS PID file).
// localOnly=true:  per-job mode (127.0.0.1, node-local PID file).
// reuseLogin: the daemon takes its login from the proxy variables, not a new one.
func startProxyDaemon(sshDest string, port int, localOnly, reuseLogin bool) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("cannot find the condatainer binary: %w", err)
	}

	// Report pipe: daemon closes write end (EOF) on success or writes error message.
	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}

	args := []string{"_proxy_daemon", "--report-fd", "3"}
	if localOnly {
		args = append(args, "--local")
	}
	if reuseLogin {
		args = append(args, "--reuse-login")
	}
	if utils.DebugMode {
		args = append(args, "--debug")
	}
	args = append(args, sshDest, strconv.Itoa(port))

	daemonCmd := exec.Command(exe, args...)
	daemonCmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	daemonCmd.ExtraFiles = []*os.File{pw} // ExtraFiles[0] → fd 3 in daemon
	// A per-job proxy reports its end on the job's log, which is a file. A pipe or a terminal is not held open.
	if utils.DebugMode || (localOnly && stderrIsFile()) {
		daemonCmd.Stderr = os.Stderr
	}

	if err := daemonCmd.Start(); err != nil {
		pw.Close()
		pr.Close()
		return fmt.Errorf("cannot start the proxy: %w", err)
	}
	pw.Close()                  // parent closes its copy of the write end
	daemonCmd.Process.Release() //nolint:errcheck

	msg, _ := io.ReadAll(pr)
	pr.Close()
	switch said := strings.TrimSpace(string(msg)); said {
	case proxy.ReadyReport:
	case "":
		return errors.New("the proxy ended before it was ready")
	default:
		return errors.New(said)
	}

	if localOnly {
		utils.PrintSuccess("Per-job proxy started on 127.0.0.1:%d (via %s)", port, sshDest)
		return nil
	}

	currentHost, _ := os.Hostname()
	utils.PrintSuccess("Proxy started on %s:%d", currentHost, port)

	utils.KeepAfterLogout("proxy")
	return nil
}

// stderrIsFile reports whether standard error is a regular file.
func stderrIsFile() bool {
	info, err := os.Stderr.Stat()
	return err == nil && info.Mode().IsRegular()
}
