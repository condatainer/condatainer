package scheduler

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/settings"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
	"github.com/condatainer/condatainer/internal/testenv"
)

// A row of the table lists everything the package reads of a scheduler.
func TestKindsAreComplete(t *testing.T) {
	if len(kinds) != len(jobenv.Schedulers) {
		t.Fatalf("%d kinds and %d schedulers in jobenv", len(kinds), len(jobenv.Schedulers))
	}
	for i, k := range kinds {
		if k.Type == "" || k.submit == "" || k.open == nil || k.parse == nil || k.env.TmpDir == "" {
			t.Errorf("%s: a field is not set", k.Type)
		}
		if k.JobID == nil || k.Resources == nil || k.JobIDExpr == "" || k.NodeNameExpr == "" {
			t.Errorf("%s: a field about its jobs is not set", k.Type)
		}
		if p := k.script; p.ext == "" || p.jobID == "" || p.arrayIndex == "" || (p.directives == nil) != (k.prefix == "") || (p.directives == nil) != (p.submitFile != nil) {
			t.Errorf("%s: a job script needs its IDs, and either directives or a submit file", k.Type)
		}
		if k.env.Job != jobenv.Schedulers[i].Job {
			t.Errorf("%s: job variable %q, jobenv has %q", k.Type, k.env.Job, jobenv.Schedulers[i].Job)
		}
		if s := k.open("/x/" + k.submit); s.Kind().Type != k.Type || s.Bin() != "/x/"+k.submit {
			t.Errorf("%s opens a %s at %s", k.Type, s.Kind().Type, s.Bin())
		}
		if (k.prefix == "") != (k.controlFlags == nil) || (k.prefix == "") != (k.parseOnly != "") {
			t.Errorf("%s: a scheduler has directives with flags, or a file of its own", k.Type)
		}
	}
}

// Only the scheduler whose job variable is set says that the process runs in its job.
func TestKindInsideJob(t *testing.T) {
	for _, in := range kinds {
		clearJobEnvVars(t)
		t.Setenv(in.env.Job, "1")
		for _, k := range kinds {
			if got := k.InsideJob(); got != (k == in) {
				t.Errorf("in a job of %s: %s says %v", in.Type, k.Type, got)
			}
		}
	}
}

// The job's scheduler is read from its variables, so a container and a node without a scheduler command know it.
func TestJobKind(t *testing.T) {
	ClearActiveScheduler()
	t.Cleanup(ClearActiveScheduler)
	clearJobEnvVars(t)
	if k, id := JobKind(), CurrentJobID(); k != nil || id != "" {
		t.Errorf("outside a job: %v, %q", k, id)
	}
	for typ, want := range map[SchedulerType]string{SchedulerSLURM: "7", SchedulerPBS: "7.srv", SchedulerLSF: "7", SchedulerHTCondor: "42"} {
		clearJobEnvVars(t)
		value := want
		if typ == SchedulerHTCondor {
			value = writeJobAd(t)
		}
		t.Setenv(KindOf(typ).env.Job, value)
		if k, id := JobKind(), CurrentJobID(); k != KindOf(typ) || id != want {
			t.Errorf("in a job of %s: %v, %q; want %q", typ, k, id, want)
		}
	}

	t.Setenv("SLURM_JOB_ID", "7")
	t.Setenv("PBS_JOBID", "8.srv")
	SetActiveScheduler(newPbsClient("/x/qsub"))
	if id := CurrentJobID(); id != "8.srv" {
		t.Errorf("CurrentJobID = %q; want the active scheduler's", id)
	}
	clearJobEnvVars(t)
	t.Setenv("SLURM_JOB_ID", "7")
	if id := CurrentJobID(); id != "7" {
		t.Errorf("CurrentJobID = %q; want the job's, not the active scheduler's", id)
	}
}

func TestFindSearchesPathInOrder(t *testing.T) {
	withHost(t, "condor_submit")
	if s, err := Find(); err != nil || s.Kind().Type != SchedulerHTCondor {
		t.Errorf("Find = %v, %v", s, err)
	}
	withHost(t, "bsub", "sbatch")
	if s, err := Find(); err != nil || s.Kind().Type != SchedulerSLURM {
		t.Errorf("Find = %v, %v", s, err)
	}
	withHost(t)
	if _, err := Find(); !errors.Is(err, ErrSchedulerNotFound) {
		t.Errorf("err = %v", err)
	}
}

func TestFindGridEngine(t *testing.T) {
	t.Setenv("SGE_ROOT", "/opt/sge")
	withHost(t, "qsub")
	if _, err := Find(); !errors.Is(err, ErrSchedulerUnsupported) {
		t.Errorf("err = %v", err)
	}
	withHost(t, "qsub", "bsub")
	if s, err := Find(); err != nil || s.Kind().Type != SchedulerLSF {
		t.Errorf("Find = %v, %v", s, err)
	}
}

func TestFindConfiguredBin(t *testing.T) {
	withHost(t, "sbatch", "bsub")
	settingstest.Override(t, "scheduler.bin", "bsub")
	if s, err := Find(); err != nil || s.Kind().Type != SchedulerLSF || !filepath.IsAbs(s.Bin()) {
		t.Errorf("a plain name: %v, %v", s, err)
	}
	full := testenv.Executable(t, "qsub")
	settingstest.Override(t, "scheduler.bin", full)
	if s, err := Find(); err != nil || s.Bin() != full {
		t.Errorf("a full path: %v, %v", s, err)
	}

	// The type is known from the name, so a script is translated for it where the file is missing.
	settingstest.Override(t, "scheduler.bin", "/nonexistent/qsub")
	if _, err := Find(); !errors.Is(err, ErrSchedulerBin) {
		t.Errorf("a missing file: %v", err)
	}
	if got := HostType(); got != SchedulerPBS {
		t.Errorf("HostType = %q", got)
	}
}

func TestCanSubmit(t *testing.T) {
	withHost(t, "sbatch")
	if err := CanSubmit(); err != nil {
		t.Errorf("submit_job defaults on: %v", err)
	}
	settingstest.Override(t, "scheduler.submit_job", "false")
	if err := CanSubmit(); !errors.Is(err, ErrSubmitOff) {
		t.Errorf("submit_job off: %v", err)
	}
	if _, err := Find(); err != nil {
		t.Errorf("reading needs no submission: %v", err)
	}
}

func TestSchedulerBinValues(t *testing.T) {
	k, _ := settings.Lookup("scheduler.bin")
	for _, bin := range []string{"/usr/bin/ls", "/usr/bin/srun", "qstat"} {
		if _, err := k.Parse(bin); err == nil {
			t.Errorf("%s is accepted", bin)
		}
	}
	for _, bin := range []string{"sbatch", "/opt/slurm/bin/sbatch", "qsub", "bsub", "condor_submit"} {
		if _, err := k.Parse(bin); err != nil {
			t.Errorf("%s: %v", bin, err)
		}
	}
	if err := k.Caution("/nonexistent/sbatch"); !errors.Is(err, ErrSchedulerBin) {
		t.Errorf("caution = %v", err)
	}
}

// Work that asks for a job is told once that a setting stops it, and not when submission is off or this is a job.
func TestWarnUnusable(t *testing.T) {
	withHost(t)
	warnings := func(bin string) int {
		t.Helper()
		settingstest.Override(t, "scheduler.bin", bin)
		warnedUnusable = sync.Once{}
		out, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		real := os.Stderr
		os.Stderr = out
		defer func() { os.Stderr = real }()
		WarnUnusable()
		WarnUnusable()
		text, err := os.ReadFile(out.Name())
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(text), "No job is submitted")
	}
	if n := warnings("/nonexistent/sbatch"); n != 1 {
		t.Errorf("a missing file: %d warnings", n)
	}
	if n := warnings(""); n != 0 {
		t.Errorf("no scheduler at all: %d warnings", n)
	}
	t.Setenv("SLURM_JOB_ID", "1")
	if n := warnings("/nonexistent/sbatch"); n != 0 {
		t.Errorf("inside a job: %d warnings", n)
	}
}
