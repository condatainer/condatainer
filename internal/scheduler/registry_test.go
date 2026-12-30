package scheduler

import (
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/model"
)

func TestJobSchedulerIsOfTheJobsType(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	SetActiveScheduler(KindOf(model.SchedulerSLURM).Open("/x/sbatch"))
	t.Cleanup(ClearActiveScheduler)
	if JobScheduler("slurm") == nil || JobScheduler("") == nil {
		t.Error("the active scheduler is not given for its own type")
	}
	if s := JobScheduler("PBS"); s != nil {
		t.Errorf("a PBS job is asked of %s", s.Kind().Type)
	}
}
