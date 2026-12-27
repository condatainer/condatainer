package build

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/logging"
)

// A cancelled build is reported once: through a cancelled context, a step that was interrupted, or a build inside a build.
func TestCancelledBuildIsReportedOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		cancel bool
		err    error
		want   int
		// transfer runs a step that claims the report, and says so when told is set.
		transfer, told bool
	}{
		"context cancelled":       {cancel: true, err: ErrBuildCancelled, want: 1},
		"only a step interrupted": {err: ErrBuildCancelled, want: 1},
		"finished":                {want: 0},
		"failed":                  {err: ErrTestFailed, want: 0},
		"a download tells it":     {cancel: true, err: ErrBuildCancelled, transfer: true, told: true, want: 0},
		"a download says nothing": {cancel: true, err: ErrBuildCancelled, transfer: true, want: 1},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			ctx, cancel := context.WithCancel(logging.WithLogger(t.Context(), slog.New(slog.NewTextHandler(&out, nil))))
			defer cancel()
			outer, stopOuter := watchCancel(ctx, "tool/1.0")
			_, stopInner := watchCancel(outer, "dep/1.0")
			release := func() {}
			if tc.transfer {
				release = logging.InterruptFrom(outer).Hold()
			}
			if tc.cancel {
				cancel()
			}
			if tc.told {
				logging.InterruptFrom(outer).Tell()
			}
			release()
			stopInner(tc.err)
			stopOuter(tc.err)
			if got := strings.Count(out.String(), "Build cancelled"); got != tc.want {
				t.Errorf("reported %d times, want %d:\n%s", got, tc.want, out.String())
			}
		})
	}
}

// A command exits on a cancelled build without printing, as on any cancel.
func TestACancelledBuildIsACancel(t *testing.T) {
	if !errors.Is(fmt.Errorf("cannot build x: %w", ErrBuildCancelled), context.Canceled) {
		t.Error("ErrBuildCancelled is not a context.Canceled")
	}
}

// A step told to stop is a cancel. One that was killed is a failure that says so.
func TestAKilledStepIsNotACancel(t *testing.T) {
	for script, tc := range map[string]struct {
		cancelled bool
		failure   string
	}{
		"kill -INT $$":  {true, ""},
		"kill -TERM $$": {true, ""},
		"exit 130":      {true, ""},
		"kill -KILL $$": {false, "the step was killed"},
		"exit 137":      {false, "the step was killed"},
		"exit 3":        {false, "the step failed (exit code 3)"},
	} {
		err := exec.Command("/bin/sh", "-c", script).Run()
		if got := interrupted(err); got != tc.cancelled {
			t.Errorf("%s: interrupted = %v, want %v", script, got, tc.cancelled)
		}
		if got := stepFailed("the step", err).Error(); !tc.cancelled && got != tc.failure {
			t.Errorf("%s: %q, want %q", script, got, tc.failure)
		}
	}
}
