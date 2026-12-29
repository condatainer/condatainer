package cmd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/condatainer/condatainer/internal/helper"
	"github.com/spf13/cobra"
)

var serverReadyCmd = &cobra.Command{
	Use:   "ready",
	Short: "Report that the app is ready on its port",
	Long: `Report that the app is ready on its port, so its link opens.

- Start the app in the background first, then call this.
- It waits until the port accepts connections, for at most --wait seconds.
- When the time is up, it warns and reports the app as ready anyway.
- With --pid, it fails when the app exits before that.`,
	Example: `  condatainer _helper ready --port "$CNT_HELPER_PORT" --pid "$PID"
  condatainer _helper ready --port "$CNT_HELPER_PORT" --url-path "?folder=$CNT_HELPER_CWD"
  CNT_HELPER_URL_PATH="?token=$TOKEN" condatainer _helper ready --port "$CNT_HELPER_PORT"
  condatainer _helper ready --external-url "https://example.org/my-app"`,
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		id := serverReadyID
		if id == "" {
			id = os.Getenv("CNT_HELPER_ID")
		}
		if id == "" {
			return fmt.Errorf("--id or $CNT_HELPER_ID is required")
		}

		node := serverReadyNode
		if node == "" {
			node, _ = os.Hostname()
		}

		walltimeSec, _ := strconv.ParseInt(os.Getenv("CNT_HELPER_WALLTIME_SECS"), 10, 64)
		jobID := serverReadyJobID
		if jobID == "" {
			jobID = os.Getenv("CNT_HELPER_JOB_ID")
		}

		if serverReadyPort > 0 && serverReadyExternalURL == "" && serverReadyWait > 0 {
			timeout := time.Duration(serverReadyWait) * time.Second
			addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(serverReadyPort))
			err := waitForListener(cmd.Context(), "tcp", addr, timeout, serverReadyPID)
			switch {
			case errors.Is(err, errServerExited):
				text := fmt.Sprintf("service exited before listening on port %d", serverReadyPort)
				_ = helper.AppendEvent(id, helper.StateEvent{Type: "msg", Level: "error", Text: text})
				return err
			case err != nil:
				fmt.Fprintf(os.Stderr, "warning: port %d is not accepting connections after %s; reporting ready anyway\n",
					serverReadyPort, timeout)
			}
		}

		ev := helper.StateEvent{
			Type:        "ready",
			Port:        serverReadyPort,
			Node:        node,
			WalltimeSec: walltimeSec,
			JobID:       jobID,
			URLPath:     linkPath(serverReadyURLPath),
			ExternalURL: serverReadyExternalURL,
		}
		if err := helper.AppendEvent(id, ev); err != nil {
			return fmt.Errorf("writing ready event: %w", err)
		}
		return nil
	},
}

var (
	serverReadyID          string
	serverReadyPort        int
	serverReadyNode        string
	serverReadyURLPath     string
	serverReadyExternalURL string
	serverReadyJobID       string
	serverReadyWait        int
	serverReadyPID         int
)

var (
	errListenTimeout = errors.New("service did not accept connections in time")
	errServerExited  = errors.New("service exited before accepting connections")
)

func init() {
	serverReadyCmd.Flags().StringVar(&serverReadyID, "id", "", "Run id (default: $CNT_HELPER_ID)")
	serverReadyCmd.Flags().IntVar(&serverReadyPort, "port", 0, "Port the app listens on")
	serverReadyCmd.Flags().StringVar(&serverReadyNode, "node", "", "Node the app runs on (default: this one)")
	serverReadyCmd.Flags().StringVar(&serverReadyURLPath, "url-path", "", "Added to the link (default: $CNT_HELPER_URL_PATH)")
	serverReadyCmd.Flags().StringVar(&serverReadyExternalURL, "external-url", "", "Link of an app that is reached at another address")
	serverReadyCmd.Flags().StringVar(&serverReadyJobID, "job-id", "", "Scheduler job id (default: $CNT_HELPER_JOB_ID)")
	serverReadyCmd.Flags().IntVar(&serverReadyWait, "wait", 60, "Seconds to wait; 0 does not wait")
	serverReadyCmd.Flags().IntVar(&serverReadyPID, "pid", 0, "Process id of the app")
}

// waitForListener polls addr on network, "tcp" or "unix", until it accepts a connection.
//   - It returns errServerExited as soon as pid (when > 0) no longer exists.
//   - It returns errListenTimeout when timeout passes, or the context error when ctx ends.
func waitForListener(ctx context.Context, network, addr string, timeout time.Duration, pid int) error {
	deadline := time.Now().Add(timeout)
	for {
		if conn, err := net.DialTimeout(network, addr, time.Second); err == nil {
			conn.Close() //nolint:errcheck
			return nil
		}
		if pid > 0 && !processExists(pid) {
			return errServerExited
		}
		if time.Now().After(deadline) {
			return errListenTimeout
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// processExists reports whether pid is a live process on this host.
func processExists(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
