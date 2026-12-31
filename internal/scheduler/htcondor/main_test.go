package htcondor

import (
	"os"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/directive"
	"github.com/condatainer/condatainer/internal/scheduler/jobscript"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/testenv"
)

// writeScript writes a job script.
func writeScript(job *model.JobSpec, dir string) (string, error) {
	return jobscript.Write(Kind, model.Host{}, job, dir)
}

// readSpecs reads the directives of a script.
func readSpecs(path string) (*model.ScriptSpecs, error) {
	lines, err := directive.ReadLines(path)
	if err != nil {
		return nil, err
	}
	return Kind.Read(path, lines, model.Host{})
}

func TestMain(m *testing.M) {
	cleanup := testenv.Isolate()
	code := m.Run()
	cleanup()
	os.Exit(code)
}
