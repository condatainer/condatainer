package exec

import (
	"slices"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/runtime/container"
)

// The container is not killed before the supervised command had its time to stop. A longer time that was asked for stays.
func TestSuperviseWrapsTheCommandAndExtendsTheStop(t *testing.T) {
	for asked, want := range map[time.Duration]time.Duration{0: superviseStopGrace, time.Hour: time.Hour} {
		plan, _ := standInPlan(t, "true")
		plan.ExecOptions.StopGrace = asked
		plan.Supervise()
		if got := []string{container.BoundExecPath, "_supervise", "true"}; !slices.Equal(plan.Options.Command, got) {
			t.Errorf("command = %q, want %q", plan.Options.Command, got)
		}
		if got := plan.ExecOptions.StopGrace; got != want || got <= SuperviseGrace {
			t.Errorf("asked %s: stop grace %s, want %s", asked, got, want)
		}
	}
}
