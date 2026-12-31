package scheduler

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
)

func TestExcludeNodesRendersEachSchedulersDirective(t *testing.T) {
	settingstest.OverrideList(t, "scheduler.exclude_nodes", "node-a", "node-b.example")
	for name, tc := range map[string]struct {
		sched model.SchedulerType
		want  string
	}{
		"slurm":    {model.SchedulerSLURM, "#SBATCH --exclude=node-a,node-b.example\n"},
		"lsf":      {model.SchedulerLSF, "#BSUB -R \"select[hname!='node-a' && hname!='node-b.example']\"\n"},
		"htcondor": {model.SchedulerHTCondor, "requirements = (Machine != \"node-a\") && (Machine != \"node-b.example\")\n"},
	} {
		t.Run(name, func(t *testing.T) {
			path, err := writeScript(tc.sched, &model.JobSpec{Name: "j", Command: "true", Specs: &model.ScriptSpecs{}}, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(content), tc.want) {
				t.Errorf("script lacks %q:\n%s", tc.want, content)
			}
		})
	}
}

func TestExcludeNodesIsRefusedByPBS(t *testing.T) {
	settingstest.OverrideList(t, "scheduler.exclude_nodes", "node-a")
	_, err := writeScript(model.SchedulerPBS, &model.JobSpec{Name: "j", Command: "true", Specs: &model.ScriptSpecs{}}, t.TempDir())
	if !errors.Is(err, model.ErrExcludeNodesUnsupported) {
		t.Errorf("err = %v, want ErrExcludeNodesUnsupported", err)
	}
	cleared := &model.ScriptSpecs{Control: model.RuntimeConfig{ExcludeNodes: []string{}}}
	if _, err := writeScript(model.SchedulerPBS, &model.JobSpec{Name: "j", Command: "true", Specs: cleared}, t.TempDir()); err != nil {
		t.Errorf("an empty job list should submit on PBS: %v", err)
	}
}

// excludeScript creates a script with the given directive lines and returns the script
// the scheduler generates from its parsed specs, with ctrl applied on top.
func excludeScript(t *testing.T, sched model.SchedulerType, directive string, jobList []string) string {
	t.Helper()
	src := t.TempDir() + "/in.sh"
	if err := os.WriteFile(src, []byte("#!/bin/bash\n"+directive+"\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	specs, err := readSpecs(sched, src)
	if err != nil {
		t.Fatal(err)
	}
	if jobList != nil {
		specs.Control.ExcludeNodes = jobList
	}
	path, err := writeScript(sched, &model.JobSpec{Name: "j", Command: "true", Specs: specs}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func TestExcludeNodesJobListBeatsScriptBeatsConfig(t *testing.T) {
	settingstest.OverrideList(t, "scheduler.exclude_nodes", "from-config")
	slurm := model.SchedulerSLURM

	got := excludeScript(t, slurm, "#SBATCH --exclude=bad[1,3],x", nil)
	if !strings.Contains(got, "#SBATCH --exclude=bad[1,3],x\n") || strings.Contains(got, "from-config") {
		t.Errorf("script directive should replace the config list:\n%s", got)
	}
	got = excludeScript(t, slurm, "#SBATCH --exclude=bad[1,3],x", []string{"from-job"})
	if !strings.Contains(got, "#SBATCH --exclude=from-job\n") || strings.Contains(got, "bad[") {
		t.Errorf("job list should replace the script directive:\n%s", got)
	}
	if got = excludeScript(t, slurm, "#SBATCH -c 1", []string{}); strings.Contains(got, "--exclude") {
		t.Errorf("an empty job list should clear the config list:\n%s", got)
	}
	if got = excludeScript(t, slurm, "#SBATCH -c 1", nil); !strings.Contains(got, "#SBATCH --exclude=from-config\n") {
		t.Errorf("the config list applies when nothing else is set:\n%s", got)
	}

	lsf := model.SchedulerLSF
	if got = excludeScript(t, lsf, "#BSUB -c 1", []string{}); strings.Contains(got, "hname") {
		t.Errorf("an empty job list should clear the config list on LSF:\n%s", got)
	}
	if got = excludeScript(t, model.SchedulerHTCondor, "request_cpus = 1", []string{}); strings.Contains(got, "requirements") {
		t.Errorf("an empty job list should clear the config list on HTCondor:\n%s", got)
	}
	got = excludeScript(t, lsf, "#BSUB -m hostA", nil)
	if !strings.Contains(got, "#BSUB -m hostA\n") || strings.Contains(got, "from-config") {
		t.Errorf("a script's -m should stand over the config list:\n%s", got)
	}
	got = excludeScript(t, lsf, "#BSUB -m hostA", []string{"from-job"})
	if !strings.Contains(got, "#BSUB -m hostA\n") || !strings.Contains(got, "#BSUB -R \"select[hname!='from-job']\"\n") {
		t.Errorf("job list should narrow the script's -m:\n%s", got)
	}
}
