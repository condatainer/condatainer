package build

import (
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/settings"
)

// Build jobs take their partition and account from build.*, then scheduler.*, never from a recipe.
func TestSetJobTarget(t *testing.T) {
	override := func(key, value string) {
		restore, err := settings.OverrideValue(key, value)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(restore)
	}
	recipe := func() *model.ScriptSpecs {
		s := &model.ScriptSpecs{}
		s.Control.Partition, s.Control.Account = "recipe", "recipe"
		return s
	}

	override("scheduler.partition", "sched-part")
	override("scheduler.account", "sched-acct")
	s := recipe()
	SetJobTarget(s)
	if s.Control.Partition != "sched-part" || s.Control.Account != "sched-acct" {
		t.Errorf("scheduler fallback: %q %q", s.Control.Partition, s.Control.Account)
	}

	override("build.partition", "build-part")
	override("build.account", "build-acct")
	s = recipe()
	SetJobTarget(s)
	if s.Control.Partition != "build-part" || s.Control.Account != "build-acct" {
		t.Errorf("build config: %q %q", s.Control.Partition, s.Control.Account)
	}
}

// A build job is "cnt-b-" plus its own #NAME:, or plus the whole name/version.
func TestSetJobName(t *testing.T) {
	for _, tc := range []struct{ own, nameVersion, want string }{
		{"", "star/2.7.11b", "cnt-b-star-2.7.11b"},
		{"", "grch38/star/2.7.11b/gencode47-151", "cnt-b-grch38-star-2.7.11b-gencode47-151"},
		{"quant", "star/2.7.11b", "cnt-b-quant"},
		{"cnt-b-quant", "star/2.7.11b", "cnt-b-quant"},
	} {
		s := &model.ScriptSpecs{}
		s.Control.JobName = tc.own
		SetJobName(s, tc.nameVersion)
		if s.Control.JobName != tc.want {
			t.Errorf("own %q, %s: got %q, want %q", tc.own, tc.nameVersion, s.Control.JobName, tc.want)
		}
	}
}

func TestABuildJobTakesTheShellsRequestButKeepsItsNameAndLog(t *testing.T) {
	for name, value := range map[string]string{
		"SBATCH_PARTITION": "big", "SBATCH_TIMELIMIT": "30", "SBATCH_JOB_NAME": "other", "SBATCH_OUTPUT": "other.log",
	} {
		t.Setenv(name, value)
	}
	specs := &model.ScriptSpecs{
		Spec:    &model.ResourceSpec{Time: time.Hour, MemPerNodeMB: 100},
		Control: model.RuntimeConfig{JobName: "cnt-b-x", Stdout: "x.log", Partition: "main", Account: "lab"},
	}
	if err := ApplyShellSettings(scheduler.KindOf(model.SchedulerSLURM), specs); err != nil {
		t.Fatal(err)
	}
	if c := specs.Control; c.JobName != "cnt-b-x" || c.Stdout != "x.log" || c.Partition != "big" || c.Account != "lab" {
		t.Errorf("control = %+v", c)
	}
	if specs.Spec.Time != 30*time.Minute || specs.Spec.MemPerNodeMB != 100 {
		t.Errorf("spec = %+v", specs.Spec)
	}
}
