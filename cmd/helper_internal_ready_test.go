package cmd

import (
	"context"
	"errors"
	"net"
	"os/exec"
	"testing"
	"time"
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
