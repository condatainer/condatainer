package cmd

import (
	"context"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

// A group and each command below it share the group's start-up: lightweight commands read no host setup, and ones that run no container and expand no name need no distro.
func TestCommandsSkipTheStartUpTheirGroupSkips(t *testing.T) {
	tests := []struct {
		args        []string
		lightweight bool
		noDistro    bool
	}{
		{[]string{"env", "hook"}, true, false},
		{[]string{"host-run"}, true, false},
		{[]string{"shell", "init"}, true, false},
		{[]string{"source", "lint"}, true, false},
		{[]string{"update"}, false, true},
		{[]string{"scheduler", "info"}, false, true},
		{[]string{"search"}, false, false},
		{[]string{"overlay", "inspect"}, false, true},
		{[]string{"overlay", "check"}, false, true},
		{[]string{"overlay", "chown"}, false, true},
		{[]string{"overlay", "resize"}, false, true},
		{[]string{"overlay", "create"}, false, false},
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
		if got := needsNoDistro(cmd); got != tc.noDistro {
			t.Errorf("needsNoDistro(%v) = %v, want %v", tc.args, got, tc.noDistro)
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

// A group that only prints its help has no usage line of its own, only its subcommands.
func TestHelpOnlyGroupUsageHasNoFlagsLine(t *testing.T) {
	newGroup := func(annotations map[string]string) *cobra.Command {
		group := &cobra.Command{Use: "grp", Annotations: annotations, RunE: func(c *cobra.Command, _ []string) error { return c.Help() }}
		group.AddCommand(&cobra.Command{Use: "sub", Run: func(*cobra.Command, []string) {}})
		group.SetUsageTemplate(rootCmd.UsageTemplate())
		return group
	}
	only := newGroup(map[string]string{helpOnlyAnnotation: "true"}).UsageString()
	if !strings.Contains(only, "Usage:\n  grp [command]") {
		t.Errorf("a help-only group should list only its [command] line:\n%s", only)
	}
	if other := newGroup(nil).UsageString(); !strings.Contains(other, "Usage:\n  grp\n  grp [command]") {
		t.Errorf("a group that does something keeps its usage line:\n%s", other)
	}
}
