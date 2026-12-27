package cmd

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"
)

// A typed interrupt is left to the command. A termination signal, or an interrupt from elsewhere, stops the container.
func TestContainerContext(t *testing.T) {
	seen := make(chan os.Signal, 1) // also keeps the signal from ending the test
	signal.Notify(seen, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(seen)
	typed := inForeground
	defer func() { inForeground = typed }()

	for name, c := range map[string]struct {
		signal     syscall.Signal
		foreground bool
		cancelled  bool
	}{
		"typed interrupt": {syscall.SIGINT, true, false},
		"other interrupt": {syscall.SIGINT, false, true},
		"termination":     {syscall.SIGTERM, true, true},
	} {
		inForeground = func() bool { return c.foreground }
		parent, cancelParent := context.WithCancel(t.Context())
		ctx, stop := containerContext(parent)
		if err := syscall.Kill(os.Getpid(), c.signal); err != nil {
			t.Fatal(err)
		}
		<-seen
		cancelParent() // an interrupt cancels the process's own context too
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
		if got := ctx.Err() != nil; got != c.cancelled {
			t.Errorf("%s: cancelled = %v, want %v", name, got, c.cancelled)
		}
		stop()
	}
}

func TestContainerContextOfACancelledParent(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	cancel()
	ctx, stop := containerContext(parent)
	defer stop()
	if ctx.Err() == nil {
		t.Error("the container would start after a cancel")
	}
}
