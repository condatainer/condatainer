package lsf

import (
	"os"
	"os/exec"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/directive"
	"github.com/condatainer/condatainer/internal/scheduler/jobscript"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/testenv"
)

// lsfHost is this machine as the reader and the writer of directives see it.
func lsfHost() model.Host {
	bin, _ := exec.LookPath("bsub")
	return model.Host{Bin: bin}
}

// writeScript writes a job script.
func writeScript(job *model.JobSpec, dir string) (string, error) {
	return jobscript.Write(Kind, lsfHost(), job, dir)
}

// readSpecs reads the directives of a script.
func readSpecs(path string) (*model.ScriptSpecs, error) {
	lines, err := directive.ReadLines(path)
	if err != nil {
		return nil, err
	}
	return Kind.Read(path, lines, lsfHost())
}

func TestMain(m *testing.M) {
	cleanup := testenv.Isolate()
	code := m.Run()
	cleanup()
	os.Exit(code)
}
