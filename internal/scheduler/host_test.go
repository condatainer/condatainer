package scheduler

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/scheduler/jobscript"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/scheduler/schedulertest"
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
		if k.Type == "" || k.Submit == "" || k.Open == nil || k.Read == nil || k.Env.TmpDir == "" {
			t.Errorf("%s: a field is not set", k.Type)
		}
		if k.JobID == nil || k.Resources == nil || k.JobIDExpr == "" || k.NodeNameExpr == "" {
			t.Errorf("%s: a field about its jobs is not set", k.Type)
		}
		if p := k.Script; p.Ext == "" || p.JobID == "" || p.ArrayIndex == "" || (p.Directives == nil) != (k.Prefix == "") || (p.Directives == nil) != (p.SubmitFile != nil) {
			t.Errorf("%s: a job script needs its IDs, and either directives or a submit file", k.Type)
		}
		if k.Env.Job != jobenv.Schedulers[i].Job {
			t.Errorf("%s: job variable %q, jobenv has %q", k.Type, k.Env.Job, jobenv.Schedulers[i].Job)
		}
		if s := k.Open("/x/" + k.Submit); s.Kind().Type != k.Type || s.Bin() != "/x/"+k.Submit {
			t.Errorf("%s opens a %s at %s", k.Type, s.Kind().Type, s.Bin())
		}
		if (k.Prefix == "") != (k.ControlFlags == nil) || (k.Prefix == "") != (k.ReadExt != "") {
			t.Errorf("%s: a scheduler has directives with flags, or a file of its own", k.Type)
		}
	}
}

// Only the scheduler whose job variable is set says that the process runs in its job.
func TestKindInsideJob(t *testing.T) {
	for _, in := range kinds {
		testenv.ClearJobEnvFor(t)
		t.Setenv(in.Env.Job, "1")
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
	testenv.ClearJobEnvFor(t)
	if k, id := JobKind(), CurrentJobID(); k != nil || id != "" {
		t.Errorf("outside a job: %v, %q", k, id)
	}
	for typ, want := range map[model.SchedulerType]string{model.SchedulerSLURM: "7", model.SchedulerPBS: "7.srv", model.SchedulerLSF: "7", model.SchedulerHTCondor: "42"} {
		testenv.ClearJobEnvFor(t)
		value := want
		if typ == model.SchedulerHTCondor {
			value = filepath.Join(t.TempDir(), ".job.ad")
			if err := os.WriteFile(value, []byte("ClusterId = 42\nProcId = 3\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv(KindOf(typ).Env.Job, value)
		if k, id := JobKind(), CurrentJobID(); k != KindOf(typ) || id != want {
			t.Errorf("in a job of %s: %v, %q; want %q", typ, k, id, want)
		}
	}

	t.Setenv("SLURM_JOB_ID", "7")
	t.Setenv("PBS_JOBID", "8.srv")
	SetActiveScheduler(KindOf(model.SchedulerPBS).Open("/x/qsub"))
	if id := CurrentJobID(); id != "8.srv" {
		t.Errorf("CurrentJobID = %q; want the active scheduler's", id)
	}
	testenv.ClearJobEnvFor(t)
	t.Setenv("SLURM_JOB_ID", "7")
	if id := CurrentJobID(); id != "7" {
		t.Errorf("CurrentJobID = %q; want the job's, not the active scheduler's", id)
	}
}

func TestFindSearchesPathInOrder(t *testing.T) {
	withHost(t, "condor_submit")
	if s, err := Find(); err != nil || s.Kind().Type != model.SchedulerHTCondor {
		t.Errorf("Find = %v, %v", s, err)
	}
	withHost(t, "bsub", "sbatch")
	if s, err := Find(); err != nil || s.Kind().Type != model.SchedulerSLURM {
		t.Errorf("Find = %v, %v", s, err)
	}
	withHost(t)
	if _, err := Find(); !errors.Is(err, model.ErrSchedulerNotFound) {
		t.Errorf("err = %v", err)
	}
}

// fakeQsub puts a qsub that runs a shell text alone on PATH, with empty commands beside it, and returns its path.
func fakeQsub(t *testing.T, text string, beside ...string) string {
	t.Helper()
	withHost(t, beside...)
	path := filepath.Join(os.Getenv("PATH"), "qsub")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+text+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// The texts are what each scheduler's own qsub --version prints.
func TestFindTellsQsubsApart(t *testing.T) {
	const pbsText = "echo 'pbs_version = 23.06.06'"
	for name, tc := range map[string]struct {
		text   string
		beside []string
		want   model.SchedulerType
		reason string
	}{
		"PBS, not run":          {"exit 1", []string{"pbs_rstat"}, model.SchedulerPBS, ""},
		"a wrapper of PBS":      {pbsText, nil, model.SchedulerPBS, ""},
		"LSF's beside bsub":     {pbsText, []string{"bsub"}, model.SchedulerLSF, ""},
		"LSF's without bsub":    {"echo 'No command is specified.'; exit 255", nil, "", "is not PBS Pro's or OpenPBS's"},
		"Torque, which exits 0": {"echo 'Version: 4.2.10'; echo 'Commit: ddf5c4f'", nil, "", "is Torque's"},
		"Grid Engine, not run":  {pbsText, []string{"qconf"}, "", "is Grid Engine's"},
	} {
		t.Run(name, func(t *testing.T) {
			fakeQsub(t, tc.text, tc.beside...)
			s, err := Find()
			if tc.want == "" {
				if !errors.Is(err, model.ErrSchedulerUnsupported) || !strings.Contains(err.Error(), tc.reason) {
					t.Errorf("err = %v, want %q", err, tc.reason)
				}
				return
			}
			if err != nil || s.Kind().Type != tc.want {
				t.Errorf("Find = %v, %v", s, err)
			}
		})
	}
}

func TestQsubIsAskedOnce(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	bin := fakeQsub(t, "echo run >>"+log+"; echo 'Version: 4.2.10'")
	settingstest.Override(t, "scheduler.bin", bin)
	for range 3 {
		if err := CanSubmit(); !errors.Is(err, model.ErrSchedulerUnsupported) {
			t.Fatalf("err = %v", err)
		}
	}
	if out, _ := os.ReadFile(log); strings.Count(string(out), "run") != 1 {
		t.Errorf("qsub ran as %q, want once", out)
	}
}

func TestSchedulerType(t *testing.T) {
	bin := fakeQsub(t, "exit 1", "bsub", "sbatch")
	settingstest.Override(t, "scheduler.type", "pbs")
	if s, err := Find(); err != nil || s.Bin() != bin {
		t.Errorf("a qsub that says nothing, set by type: %v, %v", s, err)
	}
	settingstest.Override(t, "scheduler.bin", "bsub")
	if _, err := Find(); !errors.Is(err, model.ErrSchedulerType) {
		t.Errorf("a bin of another type: %v", err)
	}
	if got := HostType(); got != model.SchedulerPBS {
		t.Errorf("HostType = %q", got)
	}

	// A container without the command still writes scripts for the type.
	settingstest.Override(t, "scheduler.bin", "")
	withHost(t, "bsub")
	if _, err := Find(); !errors.Is(err, model.ErrSchedulerNotFound) {
		t.Errorf("no qsub here: %v", err)
	}
	if got := HostType(); got != model.SchedulerPBS {
		t.Errorf("HostType = %q", got)
	}
}

func TestFindConfiguredBin(t *testing.T) {
	withHost(t, "sbatch", "bsub")
	settingstest.Override(t, "scheduler.bin", "bsub")
	if s, err := Find(); err != nil || s.Kind().Type != model.SchedulerLSF || !filepath.IsAbs(s.Bin()) {
		t.Errorf("a plain name: %v, %v", s, err)
	}
	full := testenv.Executable(t, "condor_submit")
	settingstest.Override(t, "scheduler.bin", full)
	if s, err := Find(); err != nil || s.Bin() != full {
		t.Errorf("a full path: %v, %v", s, err)
	}

	// The type is known from the name, so a script is translated for it where the file is missing.
	settingstest.Override(t, "scheduler.bin", "/nonexistent/qsub")
	if _, err := Find(); !errors.Is(err, model.ErrSchedulerBin) {
		t.Errorf("a missing file: %v", err)
	}
	if got := HostType(); got != model.SchedulerPBS {
		t.Errorf("HostType = %q", got)
	}
}

func TestCanSubmit(t *testing.T) {
	withHost(t, "sbatch")
	if err := CanSubmit(); err != nil {
		t.Errorf("submit_job defaults on: %v", err)
	}
	settingstest.Override(t, "scheduler.submit_job", "false")
	if err := CanSubmit(); !errors.Is(err, model.ErrSubmitOff) {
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
	if err := k.Caution("/nonexistent/sbatch"); !errors.Is(err, model.ErrSchedulerBin) {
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

// A reader and a writer get the submit command of their own scheduler only.
func TestHostForIsOfTheOwnScheduler(t *testing.T) {
	bin := schedulertest.FakeTool(t, ":")
	dir := filepath.Dir(bin)
	if err := os.Rename(bin, filepath.Join(dir, "bsub")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if h := hostFor(KindOf(model.SchedulerLSF)); h.Bin != filepath.Join(dir, "bsub") {
		t.Errorf("LSF on its own host: %+v", h)
	}
	if h := hostFor(KindOf(model.SchedulerSLURM)); h.Bin != "" {
		t.Errorf("Slurm on an LSF host: %+v", h)
	}
}

// Two jobs of one name in the same second get files of their own, the second with -2.
func TestWriteNewJobScriptTakesTheNextFreeName(t *testing.T) {
	now := time.Date(2026, 11, 24, 4, 34, 10, 0, time.Local)
	for _, sched := range []model.SchedulerType{model.SchedulerSLURM, model.SchedulerHTCondor} {
		dir := t.TempDir()
		for _, want := range []string{"tool--1.0_20261124_043410", "tool--1.0_20261124_043410-2"} {
			specs := &model.ScriptSpecs{Spec: &model.ResourceSpec{Nodes: 1, CpusPerRank: 1}}
			job := &model.JobSpec{Name: "tool/1.0", Command: "true", Specs: specs}
			k := KindOf(sched)
			path, err := jobscript.WriteNew(k, hostFor(k), job, dir, now)
			if err != nil || strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)) != want || specs.Control.Stdout != filepath.Join(dir, want+".log") {
				t.Errorf("%s: %s logs to %s, %v; want %s", sched, path, specs.Control.Stdout, err, want)
			}
		}
	}
}
