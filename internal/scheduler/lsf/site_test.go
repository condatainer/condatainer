package lsf

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/directive"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// lsfLines is the #BSUB lines of a job CondaTainer writes from a script's own lines.
func lsfLines(t *testing.T, lines ...string) ([]string, *model.ScriptSpecs) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s.sh")
	if err := os.WriteFile(path, []byte("#!/bin/bash\n"+strings.Join(lines, "\n")+"\ntrue\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	specs, err := readSpecs(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := lsfDirectives(&model.JobSpec{Specs: specs}, lsfHost())
	if err != nil {
		t.Fatal(err)
	}
	return got, specs
}

func TestLsfMemoryIsInTheTermsOfTheSite(t *testing.T) {
	const (
		cpus  = `#BSUB -R "span[hosts=1] rusage[mem=%]"`
		ptile = `#BSUB -R "span[ptile=2] rusage[mem=%]"`
		free  = `#BSUB -R "rusage[mem=%]"`
	)
	for _, tc := range []struct {
		name, line, mem string
		perTask         bool
		want            string // the value of rusage[mem=] written back
		perNode         int64  // 0 = not known, since LSF chooses the nodes
	}{
		{"CPUs, plain, per host", cpus, "4000", false, "4000MB", 4000},
		{"CPUs, plain, per task", cpus, "4000", true, "4000MB", 0},
		{"CPUs, for the host", cpus, "4000/host", true, "1000MB", 4000},
		{"CPUs, for each task", cpus, "1000/task", false, "4000MB", 0},
		{"CPUs, for the job", cpus, "4000/job", false, "4000MB", 4000},
		{"ranks, plain, per host", ptile, "4000", false, "4000MB", 4000},
		{"ranks, for each task", ptile, "1000/task", false, "2000MB", 2000},
		{"ranks, for the job", ptile, "4000/job", false, "2000MB", 2000},
		{"free ranks, plain, per host", free, "4000", false, "4000MB", 4000},
		{"free ranks, for each task", free, "1000/task", false, "1000MB/task", 0},
		{"free ranks, for each task, per task", free, "1000/task", true, "1000MB", 0},
		{"free ranks, for the job", free, "4000/job", false, "1000MB/task", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lsfSite(t, tc.perTask)
			got, specs := lsfLines(t, "#BSUB -n 4", strings.Replace(tc.line, "%", tc.mem, 1))
			if !strings.Contains(strings.Join(got, "\n"), "rusage[mem="+tc.want+"]") {
				t.Errorf("wrote %q, want mem=%s", got, tc.want)
			}
			if tc.perNode > 0 && specs.Spec.GetMemPerNodeMB() != tc.perNode {
				t.Errorf("memory per node = %d, want %d", specs.Spec.GetMemPerNodeMB(), tc.perNode)
			}
		})
	}
}

// The site is asked beside the submit command, and only on a machine that has LSF.
func TestLsfSiteIsAskedBesideTheSubmitCommand(t *testing.T) {
	lsfSite(t, true)
	h := lsfHost()
	if h.Bin == "" || !lsfReservesPerTask(h) {
		t.Errorf("host %+v: the answer of its bparams is not read", h)
	}
	if lsfReservesPerTask(model.Host{}) {
		t.Error("a machine without LSF reserves for each task")
	}
}

func TestLsfRefusesAnUnknownMemoryScope(t *testing.T) {
	var span lsfSpanInfo
	if err := parseLsfRequirement("rusage[mem=400/core]", &model.ResourceSpec{}, &span); err == nil {
		t.Error("mem=400/core was read")
	}
}

func TestLsfConfIsReadWhereTheEnvironmentIsSilent(t *testing.T) {
	dir := t.TempDir()
	conf := "# LSB_RESOURCE_ENFORCE=no\nLSF_UNIT_FOR_LIMITS=GB\nLSB_RESOURCE_ENFORCE=\"memory cpu\"\n"
	if err := os.WriteFile(filepath.Join(dir, "lsf.conf"), []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LSF_ENVDIR", dir)
	for _, key := range []string{"LSB_RESOURCE_ENFORCE", "LSF_UNIT_FOR_LIMITS", "LSB_JOB_MEMLIMIT", "LSB_MEMLIMIT_ENFORCE"} {
		t.Setenv(key, "")
	}
	if got := lsfConf("LSB_RESOURCE_ENFORCE"); got != "memory cpu" {
		t.Errorf("LSB_RESOURCE_ENFORCE = %q", got)
	}
	if lsfMemoryEnforcement() != lsfMemEnforcementPerProcess {
		t.Error("the enforcement in lsf.conf is not seen")
	}
	t.Setenv("LSF_UNIT_FOR_LIMITS", "KB")
	if got := lsfConf("LSF_UNIT_FOR_LIMITS"); got != "KB" {
		t.Errorf("LSF_UNIT_FOR_LIMITS = %q, want the environment's", got)
	}
}

func TestLsfKeepsTheMemoryLimitOfAScript(t *testing.T) {
	t.Setenv("LSB_RESOURCE_ENFORCE", "memory")
	got, _ := lsfLines(t, "#BSUB -n 1", "#BSUB -M 150MB")
	var limits []string
	for _, d := range got {
		if directive.Matches(d, "-M") {
			limits = append(limits, d)
		}
	}
	if !slices.Equal(limits, []string{"-M 150MB"}) {
		t.Errorf("limits = %q, want the script's alone", limits)
	}
}

func TestLsfQuotesAWordWithASpace(t *testing.T) {
	got, specs := lsfLines(t, `#BSUB -J "my job"`, `#BSUB -q "short normal"`, "#BSUB -P lab")
	if specs.Control.JobName != "my job" || specs.Control.Partition != "short normal" {
		t.Errorf("read %q and %q", specs.Control.JobName, specs.Control.Partition)
	}
	for _, want := range []string{`-J "my job"`, `-q "short normal"`, "-P lab"} {
		if !slices.Contains(got, want) {
			t.Errorf("%q lacks %s", got, want)
		}
	}
}
