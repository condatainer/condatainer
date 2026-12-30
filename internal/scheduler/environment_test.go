package scheduler

import (
	"os"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// A PBS script asks for the whole environment once, whether or not the user's
// script already did.
func TestPbsScriptCarriesTheEnvironment(t *testing.T) {
	for name, flags := range map[string][]string{
		"added":           nil,
		"already present": {"-V"},
	} {
		t.Run(name, func(t *testing.T) {
			jobSpec := &model.JobSpec{
				Name:    "test/job",
				Command: "echo hello",
				Specs:   &model.ScriptSpecs{RemainingFlags: flags, Spec: &model.ResourceSpec{CpusPerRank: 1}},
			}
			scriptPath, err := writeScript(model.SchedulerPBS, jobSpec, t.TempDir())
			if err != nil {
				t.Fatalf("writeScript: %v", err)
			}
			content, err := os.ReadFile(scriptPath)
			if err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(string(content), "#PBS -V\n"); n != 1 {
				t.Errorf("script has %d `#PBS -V` lines, want 1:\n%s", n, content)
			}
		})
	}
}
