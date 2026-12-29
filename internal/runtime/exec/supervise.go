package exec

import (
	"slices"
	"time"

	"github.com/condatainer/condatainer/internal/runtime/container"
)

const (
	// SuperviseCommand is the hidden condatainer command that runs a command in the container and passes a stop on to all it started.
	SuperviseCommand = "_supervise"
	// SuperviseGrace is how long the command and what it started have to end after a stop.
	SuperviseGrace = 25 * time.Second
	// superviseStopGrace leaves the container time to unmount after SuperviseGrace.
	superviseStopGrace = SuperviseGrace + 5*time.Second
)

// Supervise makes a plan run its command under SuperviseCommand, and gives the container at least the time that takes to stop.
func (p *Plan) Supervise() {
	p.Options.Command = slices.Concat([]string{container.BoundExecPath, SuperviseCommand}, p.Options.Command)
	p.ExecOptions.StopGrace = max(p.ExecOptions.StopGrace, superviseStopGrace)
}
