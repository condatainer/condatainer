package cmd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/condatainer/condatainer/internal/helper"
	"github.com/spf13/cobra"
)

var helperGateCmd = &cobra.Command{
	Use:   "gate [flags] -- <command> [args...]",
	Short: "Start an app that listens on a socket, and report when it is ready",
	Long: `Start an app that listens on a Unix socket, and report when it is ready.

- Use it as the last command of the script. It runs until the app exits.
- It exits with the app's exit code, so an app that fails shows as failed.
- The app must stay in the foreground, not turn itself into a daemon.
- {socket} in the command becomes the path of a socket the gate chooses.
- With --socket, the command is used as written.
- After --wait seconds with no socket, it warns and reports ready anyway.`,
	Example: `  condatainer _helper gate -- my-app --socket {socket}
  condatainer _helper gate -- my-app --bind unix:{socket}`,
	Args: func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return errors.New("give the command that starts the app after --")
		}
		return nil
	},
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runHelperGate(cmd.Context(), args)
	},
}

var (
	helperGateSocket  string
	helperGateURLPath string
	helperGateWait    int
)

const (
	gateSocketMark   = "{socket}"       // what the gate replaces with the socket's path in the app's command
	gatePollInterval = time.Second      // how often the gate checks whether a port is asked for
	gateStopGrace    = 30 * time.Second // how long the app has to end after SIGTERM before it is killed
)

// scriptEnv is the environment the script calls with, taken before condatainer sets variables of its own.
var scriptEnv = os.Environ()

func init() {
	helperGateCmd.Flags().StringVar(&helperGateSocket, "socket", "", "Unix socket the app listens on, in place of {socket}")
	helperGateCmd.Flags().StringVar(&helperGateURLPath, "url-path", "", "Added to the link (default: $CNT_HELPER_URL_PATH)")
	helperGateCmd.Flags().IntVar(&helperGateWait, "wait", 60, "Seconds to wait; 0 does not wait")
	// The app's own flags are not the gate's, also without the --.
	helperGateCmd.Flags().SetInterspersed(false)
}

// gateSocketFor returns the socket the app listens on, and the command that starts the app.
//   - Without --socket, it is a socket in the job's private folder, whose path replaces {socket} anywhere in an argument.
//   - With --socket, the command is left as written.
func gateSocketFor(socket string, command []string) (string, []string, error) {
	if socket != "" {
		return socket, command, nil
	}
	if !slices.ContainsFunc(command, func(arg string) bool { return strings.Contains(arg, gateSocketMark) }) {
		return "", nil, errors.New("the command has no " + gateSocketMark + ", and --socket is not given")
	}
	dir := os.Getenv("CNT_HELPER_TMPDIR")
	if dir == "" {
		return "", nil, errors.New("$CNT_HELPER_TMPDIR is required")
	}
	socket = filepath.Join(dir, "app.sock")
	filled := make([]string, len(command))
	for i, arg := range command {
		filled[i] = strings.ReplaceAll(arg, gateSocketMark, socket)
	}
	return socket, filled, nil
}

// gateApp is the app a gate started.
type gateApp struct {
	cmd    *exec.Cmd
	exited chan struct{} // closed once the app has ended
}

// appExitError is the exit code of an app that failed, which the gate exits with too.
type appExitError int

func (e appExitError) Error() string { return fmt.Sprintf("the app exited with code %d", int(e)) }
func (e appExitError) ExitCode() int { return int(e) }

// startGateApp starts the app in the gate's process group, with the environment and the output of the script.
func startGateApp(command []string) (*gateApp, error) {
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Env, cmd.Stdout, cmd.Stderr = scriptEnv, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting the app: %w", err)
	}
	app := &gateApp{cmd: cmd, exited: make(chan struct{})}
	go func() {
		_ = cmd.Wait() // the result is read from ProcessState
		close(app.exited)
	}()
	return app, nil
}

// result waits for the app and returns nil for exit code 0, else its code as an appExitError. An app ended by a signal has the code 128 plus the signal, as in a shell.
func (a *gateApp) result() error {
	<-a.exited
	code := a.cmd.ProcessState.ExitCode()
	if status, ok := a.cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		code = 128 + int(status.Signal())
	}
	if code == 0 {
		return nil
	}
	return appExitError(code)
}

// stop ends an app that still runs, and returns once it has.
func (a *gateApp) stop() {
	_ = a.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-a.exited:
	case <-time.After(gateStopGrace):
		_ = a.cmd.Process.Kill()
		<-a.exited
	}
}

// waitForSocket waits until the app accepts connections on socket, for at most timeout. It ends early when the app exits.
func (a *gateApp) waitForSocket(ctx context.Context, socket string, timeout time.Duration) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-a.exited:
			cancel()
		case <-ctx.Done():
		}
	}()
	err := waitForListener(ctx, "unix", socket, timeout, 0)
	select {
	case <-a.exited:
		return errServerExited
	default:
		return err
	}
}

// runHelperGate starts the app, reports the run ready and stays until the app exits.
//   - It returns the app's exit code. A signal that stops the gate stops the app.
//   - It listens on no port until the dashboard asks for one, or from the start with helper.connect=direct.
//   - An app that exits before its socket opens is an error, and no ready event is written.
//   - The token is in the ready event only.
func runHelperGate(ctx context.Context, command []string) error {
	id := os.Getenv("CNT_HELPER_ID")
	if id == "" {
		return errors.New("$CNT_HELPER_ID is required")
	}
	port, err := strconv.Atoi(os.Getenv("CNT_HELPER_PORT"))
	if err != nil {
		return fmt.Errorf("reading $CNT_HELPER_PORT: %w", err)
	}
	given, command, err := gateSocketFor(helperGateSocket, command)
	if err != nil {
		return err
	}
	if err := helper.CheckSocketPath(given); err != nil {
		return err
	}
	socket, err := filepath.Abs(given)
	if err != nil {
		return err
	}

	app, err := startGateApp(command)
	if err != nil {
		_ = helper.AppendEvent(id, helper.StateEvent{Type: "msg", Level: "error", Text: err.Error()})
		return err
	}
	defer app.stop()

	if helperGateWait > 0 {
		timeout := time.Duration(helperGateWait) * time.Second
		err := app.waitForSocket(ctx, given, timeout)
		switch {
		case errors.Is(err, errListenTimeout):
			fmt.Fprintf(os.Stderr, "warning: %s is not accepting connections after %s; reporting ready anyway\n", given, timeout)
		case errors.Is(err, errServerExited):
			_ = helper.AppendEvent(id, helper.StateEvent{Type: "msg", Level: "error", Text: "service exited before listening on its socket"})
			if failed := app.result(); failed != nil {
				return failed
			}
			return err
		case err != nil:
			app.stop()
			return app.result()
		}
	}

	token, err := helper.NewGateToken()
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: helper.NewGate(socket, token), ReadHeaderTimeout: 10 * time.Second}
	defer srv.Close() //nolint:errcheck
	failed := make(chan error, 1)
	open := func() (int, error) {
		ln, err := listenGate(port)
		if err != nil {
			return 0, err
		}
		go func() { failed <- srv.Serve(ln) }()
		return ln.Addr().(*net.TCPAddr).Port, nil
	}

	gatePort := 0
	if os.Getenv("CNT_HELPER_BIND_ALL") == "1" {
		if gatePort, err = open(); err != nil {
			return err
		}
		port = gatePort // direct access goes to the port of the ready event
	}
	if err := helper.PrepareGateRequest(id); err != nil {
		return err
	}

	node, _ := os.Hostname()
	walltimeSec, _ := strconv.ParseInt(os.Getenv("CNT_HELPER_WALLTIME_SECS"), 10, 64)
	if err := helper.AppendEvent(id, helper.StateEvent{
		Type:        "ready",
		Port:        port,
		Node:        node,
		WalltimeSec: walltimeSec,
		JobID:       os.Getenv("CNT_HELPER_JOB_ID"),
		URLPath:     linkPath(helperGateURLPath),
		GateToken:   token,
		Socket:      socket,
		GatePort:    gatePort,
	}); err != nil {
		return fmt.Errorf("writing ready event: %w", err)
	}

	tick := time.NewTicker(gatePollInterval)
	defer tick.Stop()
	for {
		select {
		case err := <-failed:
			return err
		case <-ctx.Done():
			app.stop()
			return app.result()
		case <-app.exited:
			return app.result()
		case <-tick.C:
			if gatePort == 0 && helper.GatePortRequested(id) {
				if gatePort, err = open(); err != nil {
					return err
				}
				if err := helper.AppendEvent(id, helper.StateEvent{Type: "gate", GatePort: gatePort}); err != nil {
					return fmt.Errorf("writing gate event: %w", err)
				}
			}
		}
	}
}

// listenGate listens on port, or on any free one when another process has taken it.
func listenGate(port int) (net.Listener, error) {
	addr := os.Getenv("CNT_HELPER_BIND_ADDR")
	if addr == "" {
		addr = "127.0.0.1"
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(addr, strconv.Itoa(port)))
	if err != nil {
		return net.Listen("tcp", net.JoinHostPort(addr, "0"))
	}
	return ln, nil
}
