package cmd

import (
	"context"
	"syscall"
	"testing"
	"time"
)

// A group and each command below it share the group's start-up: lightweight commands read no host setup, and host-only ones need no distro.
func TestCommandsSkipTheStartUpTheirGroupSkips(t *testing.T) {
	tests := []struct {
		args        []string
		lightweight bool
		hostOnly    bool
	}{
		{[]string{"env", "hook"}, true, false},
		{[]string{"host-run"}, true, false},
		{[]string{"shell", "init"}, true, false},
		{[]string{"source", "lint"}, true, false},
		{[]string{"update"}, false, true},
		{[]string{"scheduler", "info"}, false, true},
		{[]string{"search"}, false, true},
		{[]string{"create"}, false, false},
		{[]string{"config", "check"}, false, false},
	}
	for _, tc := range tests {
		cmd, _, err := rootCmd.Find(tc.args)
		if err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if got := isLightweightCommand(cmd); got != tc.lightweight {
			t.Errorf("isLightweightCommand(%v) = %v, want %v", tc.args, got, tc.lightweight)
		}
		if got := isHostOnlyCommand(cmd); got != tc.hostOnly {
			t.Errorf("isHostOnlyCommand(%v) = %v, want %v", tc.args, got, tc.hostOnly)
		}
	}
}

// A signal cancels with context.Canceled as the cause, which is what a stopped request then returns.
func TestAnInterruptIsAPlainCancel(t *testing.T) {
	ctx, cancel := interruptContext(context.Background())
	defer cancel()
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the signal did not cancel the context")
	}
	if cause := context.Cause(ctx); cause != context.Canceled {
		t.Errorf("cause = %v, want context.Canceled", cause)
	}
}
