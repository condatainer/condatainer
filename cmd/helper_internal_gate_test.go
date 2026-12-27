package cmd

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/helper"
)

// gateRun sets the job's variables and flags for a gate. The command it returns stands for the app, and end makes it exit with code 7.
func gateRun(t *testing.T) (id string, app []string, end func()) {
	t.Helper()
	port, err := pickFreePort()
	if err != nil {
		t.Fatal(err)
	}
	id = "svc-1"
	dir := t.TempDir()
	t.Setenv("CNT_HELPER_ID", id)
	t.Setenv("CNT_HELPER_STATE_DIR", dir)
	t.Setenv("CNT_HELPER_PORT", strconv.Itoa(port))
	t.Setenv("CNT_HELPER_BIND_ADDR", "")
	t.Setenv("CNT_HELPER_BIND_ALL", "")
	helperGateSocket = filepath.Join(dir, "s")
	helperGateURLPath, helperGateWait = "?folder=/x", 10
	ended := filepath.Join(dir, "end")
	end = func() {
		if err := os.WriteFile(ended, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return id, []string{"sh", "-c", `while [ ! -e "$0" ]; do sleep 0.05; done; exit 7`, ended}, end
}

func TestGateServesUntilTheAppExits(t *testing.T) {
	id, app, end := gateRun(t)
	ln, err := net.Listen("unix", helperGateSocket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})) //nolint:errcheck

	ended := make(chan error, 1)
	go func() { ended <- runHelperGate(context.Background(), app) }()

	var ready helper.StateEvent
	for deadline := time.Now().Add(5 * time.Second); ready.Type != "ready"; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no ready event")
		}
		events, _, _ := helper.ReadEventsFrom(id, 0)
		if len(events) > 0 {
			ready = events[0]
		}
	}
	if ready.GateToken == "" || ready.Socket != helperGateSocket || ready.URLPath != "?folder=/x" || strconv.Itoa(ready.Port) != os.Getenv("CNT_HELPER_PORT") {
		t.Fatalf("ready event = %+v", ready)
	}
	// No port is open until one is asked for.
	if conn, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(ready.Port)); err == nil {
		conn.Close()
		t.Fatal("the port is open and nobody asked for it")
	}
	if ready.GatePort != 0 {
		t.Errorf("the ready event names gate port %d", ready.GatePort)
	}
	// The run's port is taken by then, so the gate listens on another.
	taken, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(ready.Port))
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	port, err := helper.OpenGatePort(ctx, id)
	if err != nil || port == ready.Port {
		t.Fatalf("gate port %d, %v", port, err)
	}
	req, _ := http.NewRequest("GET", "http://127.0.0.1:"+strconv.Itoa(port)+"/", nil)
	req.Header.Set(helper.GateHeader, ready.GateToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status %d with the token of the ready event", resp.StatusCode)
	}

	end()
	select {
	case err := <-ended:
		if err != appExitError(7) {
			t.Errorf("gate ended with %v, want the app's code 7", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the gate outlives the app")
	}
}

// The run is not reported ready, and a failed app's code is passed on. One that ended with 0 is a failure too.
func TestGateFailsWhenTheAppExitsBeforeItsSocketOpens(t *testing.T) {
	for script, want := range map[string]error{"exit 3": appExitError(3), "kill -9 $$": appExitError(137), "exit 0": errServerExited} {
		id, _, _ := gateRun(t)
		if err := runHelperGate(context.Background(), []string{"sh", "-c", script}); !errors.Is(err, want) {
			t.Errorf("%s: err = %v, want %v", script, err, want)
		}
		events, _, _ := helper.ReadEventsFrom(id, 0)
		for _, ev := range events {
			if ev.Type == "ready" {
				t.Errorf("%s: a ready event was written", script)
			}
		}
	}
}

// A stop reaches the app, which ends in its own way before the gate does.
func TestGateStopsTheApp(t *testing.T) {
	gateRun(t)
	started := filepath.Join(t.TempDir(), "started")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		ended <- runHelperGate(ctx, []string{"sh", "-c", `trap 'exit 5' TERM; : > "$0"; while :; do sleep 0.05; done`, started})
	}()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the app did not start")
		}
	}
	cancel()
	select {
	case err := <-ended:
		if err != appExitError(5) {
			t.Errorf("err = %v, want the app's code 5", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the app was not stopped")
	}
}

func TestGateOpensItsPortFromTheStartForDirectAccess(t *testing.T) {
	id, app, end := gateRun(t)
	t.Setenv("CNT_HELPER_BIND_ALL", "1")
	ln, err := net.Listen("unix", helperGateSocket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ended := make(chan error, 1)
	go func() { ended <- runHelperGate(context.Background(), app) }()

	var gate helper.Gate
	for deadline := time.Now().Add(5 * time.Second); gate.Token == ""; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no ready event")
		}
		gate, _ = helper.ReadGate(id)
	}
	conn, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(gate.Port))
	if err != nil {
		t.Fatalf("gate port %d: %v", gate.Port, err)
	}
	conn.Close()
	end()
	<-ended
}

// The gate chooses the socket and writes its path into the command, unless --socket names one.
func TestGateFillsInTheSocket(t *testing.T) {
	t.Setenv("CNT_HELPER_TMPDIR", "/job/tmp")
	for _, tc := range []struct {
		socket        string
		command, want []string
		wantSocket    string
	}{
		{"", []string{"app", "--socket", "{socket}", "--bind=unix:{socket}"}, []string{"app", "--socket", "/job/tmp/app.sock", "--bind=unix:/job/tmp/app.sock"}, "/job/tmp/app.sock"},
		{"/x/s", []string{"app", "{socket}"}, []string{"app", "{socket}"}, "/x/s"},
	} {
		socket, command, err := gateSocketFor(tc.socket, tc.command)
		if err != nil || socket != tc.wantSocket || !slices.Equal(command, tc.want) {
			t.Errorf("%q %q = %q, %q, %v", tc.socket, tc.command, socket, command, err)
		}
	}
	if _, _, err := gateSocketFor("", []string{"app", "--port", "1"}); err == nil {
		t.Error("a command with no socket was accepted")
	}
	t.Setenv("CNT_HELPER_TMPDIR", "")
	if _, _, err := gateSocketFor("", []string{"app", "{socket}"}); err == nil {
		t.Error("a socket was chosen outside a job's folder")
	}
}
