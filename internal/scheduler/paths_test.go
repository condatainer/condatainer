package scheduler

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// A path that a directive line would split or cut is quoted, and reads back as it was.
func TestJobScriptPathsReadBack(t *testing.T) {
	for _, sched := range []model.SchedulerType{model.SchedulerSLURM, model.SchedulerPBS, model.SchedulerLSF} {
		work := filepath.Join(t.TempDir(), `a b#c"d'e\\f`)
		log := filepath.Join(work, "t.log")
		path, err := writeScript(sched, &model.JobSpec{
			Name: "t", Command: "true",
			Specs: &model.ScriptSpecs{Control: model.RuntimeConfig{WorkDir: work, Stdout: log}},
		}, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		got, err := readSpecs(sched, path)
		if err != nil {
			t.Fatal(err)
		}
		if got.Control.Stdout != log {
			t.Errorf("%s: Stdout = %q, want %q", sched, got.Control.Stdout, log)
		}
		if sched != model.SchedulerPBS && got.Control.WorkDir != work {
			t.Errorf("%s: WorkDir = %q, want %q", sched, got.Control.WorkDir, work)
		}
	}
}

func TestJobScriptRefusesAControlCharacter(t *testing.T) {
	for _, sched := range []model.SchedulerType{model.SchedulerSLURM, model.SchedulerPBS, model.SchedulerLSF, model.SchedulerHTCondor} {
		out := t.TempDir()
		_, err := writeScript(sched, &model.JobSpec{
			Name: "t", Command: "true",
			Specs: &model.ScriptSpecs{Control: model.RuntimeConfig{WorkDir: "/a\ntouch PWNED"}},
		}, out)
		if !errors.Is(err, model.ErrControlChar) {
			t.Errorf("%s: err = %v, want ErrControlChar", sched, err)
		}
		if entries, _ := os.ReadDir(out); len(entries) > 0 || strings.Contains(out, "PWNED") {
			t.Errorf("%s: wrote %v", sched, entries)
		}
	}
}
