package scheduler

import (
	"os"
	"testing"

	"github.com/condatainer/condatainer/internal/testenv"
)

func TestMain(m *testing.M) {
	cleanup := testenv.Isolate()
	code := m.Run()
	cleanup()
	os.Exit(code)
}

// writeScript writes the job script of a scheduler type.
func writeScript(t SchedulerType, job *JobSpec, dir string) (string, error) {
	return WriteJobScript(KindOf(t), job, dir)
}

// readSpecs reads the directives of a script written for a scheduler type.
func readSpecs(t SchedulerType, path string) (*ScriptSpecs, error) {
	lines, err := readFileLines(path)
	if err != nil {
		return nil, err
	}
	k := KindOf(t)
	return k.parse(path, lines, hostFor(k))
}
