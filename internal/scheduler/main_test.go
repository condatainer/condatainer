package scheduler

import (
	"os"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/directive"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/testenv"
)

func TestMain(m *testing.M) {
	cleanup := testenv.Isolate()
	code := m.Run()
	cleanup()
	os.Exit(code)
}

// writeScript writes the job script of a scheduler type.
func writeScript(t model.SchedulerType, job *model.JobSpec, dir string) (string, error) {
	return WriteJobScript(KindOf(t), job, dir)
}

// readSpecs reads the directives of a script written for a scheduler type.
func readSpecs(t model.SchedulerType, path string) (*model.ScriptSpecs, error) {
	lines, err := directive.ReadLines(path)
	if err != nil {
		return nil, err
	}
	k := KindOf(t)
	return k.Read(path, lines, hostFor(k))
}
