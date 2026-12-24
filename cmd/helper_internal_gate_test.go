package cmd

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/helper"
)

// gateRun sets the job's variables and flags for a gate in front of a process that stands for the app.
func gateRun(t *testing.T) (id string, app *exec.Cmd) {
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
	app = exec.Command("sleep", "30")
	if err := app.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Process.Kill(); _ = app.Wait() })
	helperGateSocket, helperGatePID = filepath.Join(dir, "s"), app.Process.Pid
	helperGateURLPath, helperGateWait = "?folder=/x", 10
	return id, app
}

func TestGateServesUntilTheAppExits(t *testing.T) {
	id, app := gateRun(t)
	ln, err := net.Listen("unix", helperGateSocket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})) //nolint:errcheck

	ended := make(chan error, 1)
	go func() { ended <- runHelperGate(context.Background()) }()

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

	_ = app.Process.Kill()
	_ = app.Wait()
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("gate ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the gate outlives the app")
	}
}

func TestGateFailsWhenTheAppExitsBeforeItsSocketOpens(t *testing.T) {
	id, app := gateRun(t)
	_ = app.Process.Kill()
	_ = app.Wait()
	if err := runHelperGate(context.Background()); !errors.Is(err, errServerExited) {
		t.Fatalf("err = %v, want errServerExited", err)
	}
	events, _, _ := helper.ReadEventsFrom(id, 0)
	for _, ev := range events {
		if ev.Type == "ready" {
			t.Error("a ready event was written")
		}
	}
}

func TestGateOpensItsPortFromTheStartForDirectAccess(t *testing.T) {
	id, app := gateRun(t)
	t.Setenv("CNT_HELPER_BIND_ALL", "1")
	ln, err := net.Listen("unix", helperGateSocket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ended := make(chan error, 1)
	go func() { ended <- runHelperGate(context.Background()) }()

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
	_ = app.Process.Kill()
	_ = app.Wait()
	<-ended
}
