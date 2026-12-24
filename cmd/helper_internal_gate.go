package cmd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/condatainer/condatainer/internal/helper"
	"github.com/spf13/cobra"
)

var helperGateCmd = &cobra.Command{
	Use:   "gate",
	Short: "Report an app that listens on a socket, and open a port with a token check when asked",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		return runHelperGate(cmd.Context())
	},
}

var (
	helperGateSocket  string
	helperGatePID     int
	helperGateURLPath string
	helperGateWait    int
)

// gatePollInterval is how often the gate checks that the app still runs and whether a port is asked for.
const gatePollInterval = time.Second

func init() {
	helperGateCmd.Flags().StringVar(&helperGateSocket, "socket", "", "Unix socket the app listens on")
	helperGateCmd.Flags().IntVar(&helperGatePID, "pid", 0, "App process ID; the gate ends when it exits")
	helperGateCmd.Flags().StringVar(&helperGateURLPath, "url-path", "", "URL path/query appended to proxy URL")
	helperGateCmd.Flags().IntVar(&helperGateWait, "wait", 60, "Seconds to wait for the socket to accept connections before reporting ready (0 = don't wait)")
	_ = helperGateCmd.MarkFlagRequired("socket")
	_ = helperGateCmd.MarkFlagRequired("pid")
}

// runHelperGate reports the run ready and stays until the app exits.
//   - It listens on no port until the dashboard asks for one, or from the start with helper.connect=direct.
//   - An app that exits before its socket opens is an error, and no ready event is written.
//   - The token is in the ready event only.
func runHelperGate(ctx context.Context) error {
	id := os.Getenv("CNT_HELPER_ID")
	if id == "" {
		return errors.New("$CNT_HELPER_ID is required")
	}
	port, err := strconv.Atoi(os.Getenv("CNT_HELPER_PORT"))
	if err != nil {
		return fmt.Errorf("reading $CNT_HELPER_PORT: %w", err)
	}
	if err := helper.CheckSocketPath(helperGateSocket); err != nil {
		return err
	}
	socket, err := filepath.Abs(helperGateSocket)
	if err != nil {
		return err
	}

	if helperGateWait > 0 {
		timeout := time.Duration(helperGateWait) * time.Second
		err := waitForListener(ctx, "unix", helperGateSocket, timeout, helperGatePID)
		switch {
		case errors.Is(err, errListenTimeout):
			fmt.Fprintf(os.Stderr, "warning: %s is not accepting connections after %s; reporting ready anyway\n", helperGateSocket, timeout)
		case errors.Is(err, errServerExited):
			_ = helper.AppendEvent(id, helper.StateEvent{Type: "msg", Level: "error", Text: "service exited before listening on its socket"})
			return err
		case err != nil:
			return err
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
		URLPath:     helperGateURLPath,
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
			return ctx.Err()
		case <-tick.C:
			if !processExists(helperGatePID) {
				return nil
			}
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
