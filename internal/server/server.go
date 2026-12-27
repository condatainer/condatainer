// Package server implements the condatainer dashboard HTTP server.
// It runs on the login node, provides a web dashboard, reverse-proxies to
// helper services on compute nodes via SSH tunnels, and streams SSE logs.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/utils"
)

// taskEntry tracks an in-progress background task (overlay creation, etc.).
type taskEntry struct {
	broker   *SSEBroker
	cancel   context.CancelFunc
	finished atomic.Bool // the task's goroutine has ended
}

// srv is the central server instance shared by all handlers.
type srv struct {
	port      int
	socket    bool // served on the worker's socket: the socket is the login
	startTime time.Time
	ctx       context.Context
	brokers   *brokerRegistry
	proxies   *proxyRegistry
	tokens    *tokenStore
	tickets   *ticketStore
	watcher   *watcher
	tasks     sync.Map // taskID → *taskEntry
}

// ErrPortInUse reports a port that another program listens on.
var ErrPortInUse = errors.New("the port is in use")

// ReadyReport is what a daemon writes to its parent once the server runs. Anything else is why it did not start.
const ReadyReport = "ready"

// RunDaemon starts the HTTP server, writes the PID file, writes ReadyReport to
// reportPipe (if non-nil), then blocks until SIGTERM/SIGINT.
// If watchPID > 0, the server also exits when that process dies (used in
// non-daemon mode to tie the server lifetime to the parent shell).
func RunDaemon(port int, reportPipe *os.File, watchPID int) error {
	report := func(msg string) {
		if reportPipe == nil {
			return
		}
		fmt.Fprint(reportPipe, msg) //nolint:errcheck
		reportPipe.Close()
		reportPipe = nil
	}

	ln, err := listen(port)
	if err != nil {
		report(err.Error())
		return err
	}
	return serve(ln, serveOptions{
		port:     ln.Addr().(*net.TCPAddr).Port,
		report:   report,
		watchPID: watchPID,
		logOut:   os.Stderr,
	})
}

// listen opens port on this host for the server. A port another program has is ErrPortInUse.
func listen(port int) (net.Listener, error) {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if errors.Is(err, syscall.EADDRINUSE) {
		err = fmt.Errorf("%w: %d", ErrPortInUse, port)
	}
	return ln, err
}

// CheckPort returns the error a server started on port would end with, or nil when it can listen there.
func CheckPort(port int) error {
	ln, err := listen(port)
	if err != nil {
		return err
	}
	return ln.Close()
}

// serveOptions is what differs between the server with a port and the socket worker.
type serveOptions struct {
	port     int
	socket   bool                 // trust the socket: no token, helpers under /h/{id}/, no PID file
	report   func(string)         // tells the starting parent how startup went, ReadyReport or an error
	watchPID int                  // exit when this process dies; 0 for none
	idle     func() time.Duration // exit after this long with no request and no task; nil for never
	logOut   io.Writer            // where the log lines go
}

// serve runs the dashboard on ln until SIGTERM or SIGINT.
func serve(ln net.Listener, o serveOptions) error {
	report := o.report
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = logging.WithLogger(ctx, slog.New(slog.NewTextHandler(o.logOut, &slog.HandlerOptions{
		Level: slog.LevelDebug,
	})))

	logger := logging.FromContext(ctx)
	slog.SetDefault(logger) // the tunnel code logs each method's attempt through slog.Default()
	s := &srv{
		port:      o.port,
		socket:    o.socket,
		startTime: time.Now(),
		ctx:       ctx,
		brokers:   newBrokerRegistry(),
		proxies:   newProxyRegistry(logger),
		tickets:   newTicketStore(),
		tokens:    newTokenStore(config.GetServerTokenPath(), logger, keyTokenDays.Get),
	}
	s.watcher = newWatcher(s)
	if !o.socket && keyRequireToken.Get() {
		if err := s.tokens.ensure(); err != nil {
			report(err.Error())
			return err
		}
	}

	mux := http.NewServeMux()
	registerRoutes(mux, s)
	var handler http.Handler = s.requireToken(s.hostDispatch(mux))
	if o.socket {
		handler = withForwardedProto(sameOrigin(mux))
	}
	handler = s.reloadConfig(handler)
	var idle *idleTracker
	if o.idle != nil {
		idle = newIdleTracker()
		handler = idle.wrap(handler)
	}
	httpServer := &http.Server{Handler: handler}

	// A stop can come as soon as the PID file is there.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)

	// Write PID file.
	host, _ := os.Hostname()
	pidFile := config.GetServerPidFilePath()
	if pidFile != "" && !o.socket {
		if err := writeState(pidFile, config.ServerState{
			Host:   host,
			Port:   o.port,
			PID:    os.Getpid(),
			Daemon: o.watchPID == 0,
		}); err != nil {
			report(fmt.Sprintf("writing PID file: %v", err))
			return err
		}
		// A server started after this one may have written its own.
		defer func() {
			if ss, err := ReadState(pidFile); err == nil && ss.PID == os.Getpid() {
				os.Remove(pidFile) //nolint:errcheck
			}
		}()
	}

	// Signal parent: ready.
	report(ReadyReport)

	// Non-daemon: exit when the parent shell dies.
	if o.watchPID > 0 {
		go func() {
			t := time.NewTicker(5 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					p, err := os.FindProcess(o.watchPID)
					if err != nil || p.Signal(syscall.Signal(0)) != nil {
						logger.Debug("server: parent shell gone, shutting down", "pid", o.watchPID)
						syscall.Kill(os.Getpid(), syscall.SIGTERM) //nolint:errcheck
						return
					}
				}
			}
		}()
	}

	// Start NFS watcher.
	go s.watcher.run(ctx)

	// A signal or the idle limit stops the server, and serve returns after the tunnels are closed.
	var once sync.Once
	shutdownDone := make(chan struct{})
	shutdown := func() {
		once.Do(func() {
			defer close(shutdownDone)
			cancel()
			shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer shutCancel()
			httpServer.Shutdown(shutCtx) //nolint:errcheck
			s.proxies.CloseAll()
		})
	}
	go func() {
		<-sig
		shutdown()
	}()
	if idle != nil {
		go s.watchIdle(idle, o.idle, shutdown)
	}

	logger.Debug("server: listening", "addr", ln.Addr().String())
	if err := httpServer.Serve(ln); err != nil && err != http.ErrServerClosed {
		return err
	}
	<-shutdownDone
	return nil
}

// writeState writes the server State JSON to the PID file.
func writeState(path string, s config.ServerState) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if !utils.EnsureWritableDir(filepath.Dir(path)) {
		return fmt.Errorf("cannot create state directory: %s", filepath.Dir(path))
	}
	return os.WriteFile(path, data, utils.PermFile)
}

// ReadState reads and parses the server State from the PID file.
func ReadState(pidFile string) (*config.ServerState, error) {
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return nil, err
	}
	var s config.ServerState
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// IsAlive reports whether the server of a PID file of this node runs.
func IsAlive(pidFile string) bool {
	ss, err := ReadState(pidFile)
	return err == nil && ss.Proc().RunsHere()
}
