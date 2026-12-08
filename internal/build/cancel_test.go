package build

import (
	"bytes"
	"context"
	"log/slog"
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
	}{
		"context cancelled":       {cancel: true, err: ErrBuildCancelled, want: 1},
		"only a step interrupted": {err: ErrBuildCancelled, want: 1},
		"finished":                {want: 0},
		"failed":                  {err: ErrTestFailed, want: 0},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			ctx, cancel := context.WithCancel(logging.WithLogger(t.Context(), slog.New(slog.NewTextHandler(&out, nil))))
			defer cancel()
			outer, stopOuter := watchCancel(ctx, "tool/1.0")
			_, stopInner := watchCancel(outer, "dep/1.0")
			if tc.cancel {
				cancel()
			}
			stopInner(tc.err)
			stopOuter(tc.err)
			if got := strings.Count(out.String(), "Build cancelled"); got != tc.want {
				t.Errorf("reported %d times, want %d:\n%s", got, tc.want, out.String())
			}
		})
	}
}
