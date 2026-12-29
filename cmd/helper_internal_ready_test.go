package cmd

import (
	"context"
	"errors"
	"net"
	"os/exec"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/helper"
)

func TestWaitForListener(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()

	if err := waitForListener(context.Background(), "tcp", addr, 2*time.Second, 0); err != nil {
		t.Fatalf("listening port: %v", err)
	}

	ln.Close()
	if err := waitForListener(context.Background(), "tcp", addr, 400*time.Millisecond, 0); !errors.Is(err, errListenTimeout) {
		t.Fatalf("closed port: err = %v, want errListenTimeout", err)
	}
}

func TestWaitForListenerStopsWhenServerExits(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	proc := exec.Command("sleep", "30")
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proc.Process.Kill(); _ = proc.Wait() })

	start := time.Now()
	go func() {
		time.Sleep(300 * time.Millisecond)
		_ = proc.Process.Kill()
		_ = proc.Wait()
	}()
	err = waitForListener(context.Background(), "tcp", addr, 10*time.Second, proc.Process.Pid)
	if !errors.Is(err, errServerExited) {
		t.Fatalf("err = %v, want errServerExited", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("waited %s after the server exited", time.Since(start))
	}
}

func TestReadyTakesTheLinkPathFromTheEnvironment(t *testing.T) {
	const id = "svc-1"
	t.Setenv("CNT_HELPER_ID", id)
	t.Setenv("CNT_HELPER_STATE_DIR", t.TempDir())
	t.Setenv("CNT_HELPER_URL_PATH", "?token=env")
	t.Cleanup(func() { serverReadyURLPath = "" })

	for _, flag := range []string{"", "?token=flag"} {
		serverReadyURLPath = flag
		if err := serverReadyCmd.RunE(serverReadyCmd, nil); err != nil {
			t.Fatal(err)
		}
	}
	events, _, err := helper.ReadEventsFrom(id, 0)
	if err != nil || len(events) != 2 {
		t.Fatalf("events = %+v, %v", events, err)
	}
	if events[0].URLPath != "?token=env" || events[1].URLPath != "?token=flag" {
		t.Errorf("link paths = %q, %q, want the variable, then the flag over it", events[0].URLPath, events[1].URLPath)
	}
}
