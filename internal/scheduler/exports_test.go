package scheduler

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/jobscript"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/scheduler/schedulertest"
	"github.com/condatainer/condatainer/internal/testenv"
)

// The Slurm, PBS and LSF job scripts export the same variables, from the one helper.
func TestScriptsExportResourceVars(t *testing.T) {
	writers := map[string]func(*model.JobSpec, string) (string, error){
		"slurm": func(j *model.JobSpec, d string) (string, error) { return writeScript(model.SchedulerSLURM, j, d) },
		"pbs":   func(j *model.JobSpec, d string) (string, error) { return writeScript(model.SchedulerPBS, j, d) },
		"lsf":   func(j *model.JobSpec, d string) (string, error) { return writeScript(model.SchedulerLSF, j, d) },
	}

	for name, write := range writers {
		t.Run(name, func(t *testing.T) {
			jobSpec := &model.JobSpec{
				Name:    "exports",
				Command: "echo hi",
				Specs:   &model.ScriptSpecs{Spec: schedulertest.HybridSpec(), RemainingFlags: []string{}},
			}
			path, err := write(jobSpec, t.TempDir())
			if err != nil {
				t.Fatalf("writeScript: %v", err)
			}
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"export NCPU=2\n", "export CNT_NCPU=2\n", "export NRANK=8\n"} {
				if !strings.Contains(string(body), want) {
					t.Errorf("script missing %q\n%s", want, body)
				}
			}
			if strings.Contains(string(body), "OMP_NUM_THREADS") {
				t.Errorf("script sets OMP_NUM_THREADS\n%s", body)
			}
		})
	}
}

func TestHTCondorScriptExportsResourceVars(t *testing.T) {
	dir := t.TempDir()
	jobSpec := &model.JobSpec{
		Name:    "exports",
		Command: "echo hi",
		Specs:   &model.ScriptSpecs{Spec: &model.ResourceSpec{CpusPerRank: 3}, RemainingFlags: []string{}},
	}
	if _, err := writeScript(model.SchedulerHTCondor, jobSpec, dir); err != nil {
		t.Fatalf("writeScript: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(dir, "exports.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"export NCPU=3\n", "export CNT_NCPU=3\n", "export NNODE=1\n"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("wrapper missing %q\n%s", want, body)
		}
	}
}

// An unparsed script has no spec to export.
func TestScriptsWithoutSpecExportNoResources(t *testing.T) {
	jobSpec := &model.JobSpec{Name: "none", Command: "echo hi", Specs: &model.ScriptSpecs{RemainingFlags: []string{}}}
	path, err := writeScript(model.SchedulerPBS, jobSpec, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(path)
	if strings.Contains(string(body), "export CNT_NCPU") {
		t.Errorf("a script without a spec exports resource variables\n%s", body)
	}
}

// unsetLoginNode leaves CNT_LOGIN_NODE unset for the test.
func unsetLoginNode(t *testing.T) {
	t.Helper()
	t.Setenv(jobscript.LoginNodeVar, "")
	os.Unsetenv(jobscript.LoginNodeVar)
}

// Every scheduler's job script records the login node, whether or not it has a resource spec.
func TestScriptsExportTheLoginNode(t *testing.T) {
	writers := map[string]func(*model.JobSpec, string) (string, error){
		"slurm": func(j *model.JobSpec, d string) (string, error) { return writeScript(model.SchedulerSLURM, j, d) },
		"pbs":   func(j *model.JobSpec, d string) (string, error) { return writeScript(model.SchedulerPBS, j, d) },
		"lsf":   func(j *model.JobSpec, d string) (string, error) { return writeScript(model.SchedulerLSF, j, d) },
		"htcondor": func(j *model.JobSpec, d string) (string, error) {
			if _, err := writeScript(model.SchedulerHTCondor, j, d); err != nil {
				return "", err
			}
			return filepath.Join(d, j.Name+".sh"), nil
		},
	}
	specs := map[string]*model.ScriptSpecs{
		"with a spec":    {Spec: schedulertest.HybridSpec(), RemainingFlags: []string{}},
		"without a spec": {RemainingFlags: []string{}},
	}
	for name, write := range writers {
		for kind, spec := range specs {
			t.Run(name+" "+kind, func(t *testing.T) {
				testenv.ClearJobEnvFor(t)
				t.Setenv(jobscript.LoginNodeVar, "login01")
				path, err := write(&model.JobSpec{Name: "login", Command: "echo hi", Specs: spec}, t.TempDir())
				if err != nil {
					t.Fatalf("writeScript: %v", err)
				}
				body, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(body), "export CNT_LOGIN_NODE=login01\n") {
					t.Errorf("script does not record the login node\n%s", body)
				}
			})
		}
	}
}

// Inside a job with no record, no node is known and the script exports none.
func TestScriptExportsNoLoginNodeWhenNoneIsKnown(t *testing.T) {
	testenv.ClearJobEnvFor(t)
	t.Setenv("SLURM_JOB_ID", "1")
	unsetLoginNode(t)
	jobSpec := &model.JobSpec{Name: "none", Command: "echo hi", Specs: &model.ScriptSpecs{RemainingFlags: []string{}}}
	path, err := writeScript(model.SchedulerSLURM, jobSpec, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(path)
	if strings.Contains(string(body), jobscript.LoginNodeVar) {
		t.Errorf("a script exports a login node that is not known\n%s", body)
	}
}

// setExports puts the process in a PBS job whose job script exports rs.
func setExports(t *testing.T, rs *model.ResourceSpec) {
	t.Helper()
	testenv.ClearJobEnvFor(t)
	t.Setenv("PBS_JOBID", "1.srv")
	t.Setenv("CNT_JOB_ID", "1.srv")
	for _, kv := range jobscript.ResourceEnvVars(rs) {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
}

func TestResourcesFromExports(t *testing.T) {
	t.Run("none set", func(t *testing.T) {
		testenv.ClearJobEnvFor(t)
		if res := resourcesFromExports(); res != nil {
			t.Fatalf("expected nil, got %+v", res)
		}
	})

	// Only the CPUs and the memory of a rank are read. The rank variables are for display.
	t.Run("round trip", func(t *testing.T) {
		setExports(t, schedulertest.HybridSpec())
		res := resourcesFromExports()
		if res == nil {
			t.Fatal("expected non-nil")
		}
		if res.CpusPerRank != 2 || res.Nodes != 0 || res.Ranks != 0 || res.RanksPerNode != 0 {
			t.Errorf("read %+v; want only 2 CPUs", res)
		}
		if got := res.GetMemPerRankMB(); got != 4096 {
			t.Errorf("memory per rank = %d MB; want 4096", got)
		}
	})

	// The CNT_ copies are read. A user's own NCPU or MEM changes nothing.
	t.Run("user variables do not shadow", func(t *testing.T) {
		setExports(t, schedulertest.HybridSpec())
		t.Setenv("NCPU", "64")
		t.Setenv("MEM", "1")
		res := resourcesFromExports()
		if res.CpusPerRank != 2 || res.GetMemPerRankMB() != 4096 {
			t.Errorf("CpusPerRank = %d, memory = %d MB; want 2 and 4096", res.CpusPerRank, res.GetMemPerRankMB())
		}
	})

	t.Run("no memory", func(t *testing.T) {
		setExports(t, &model.ResourceSpec{CpusPerRank: 4})
		res := resourcesFromExports()
		if res.CpusPerRank != 4 || res.GetMemPerRankMB() != 0 {
			t.Errorf("res = %+v", res)
		}
	})
}

// A job submitted by hand inside another job inherits its exports, and is read from the scheduler's own variables.
func TestExportsOfAnotherJobAreNotRead(t *testing.T) {
	ClearActiveScheduler()
	t.Cleanup(ClearActiveScheduler)
	setExports(t, &model.ResourceSpec{Ranks: 1, CpusPerRank: 2, MemPerNodeMB: 1024})
	t.Setenv("PBS_JOBID", "")
	os.Unsetenv("PBS_JOBID")
	t.Setenv("SLURM_JOB_ID", "2")
	t.Setenv("SLURM_CPUS_PER_TASK", "16")
	if res := CurrentJobResources(); res == nil || res.CpusPerRank != 16 {
		t.Errorf("CurrentJobResources = %+v; want this job's 16 CPUs", res)
	}
}

func TestCurrentJobResourcesPrefersExports(t *testing.T) {
	setExports(t, schedulertest.HybridSpec())
	t.Setenv("NCPUS", "8") // PBS's own value: the first chunk's CPUs
	res := CurrentJobResources()
	if res == nil || res.CpusPerRank != 2 {
		t.Fatalf("CurrentJobResources = %+v; want 2 CPUs per rank", res)
	}
}

func TestCurrentJobResourcesWithoutJob(t *testing.T) {
	testenv.ClearJobEnvFor(t)
	if res := CurrentJobResources(); res != nil {
		t.Fatalf("expected nil outside a job, got %+v", res)
	}
}

// Ranks come only from the CNT_NRANK of this job's script. A job started without CondaTainer counts as one rank.
func TestInMultiRankJob(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		want bool
	}{
		"no job":                      {nil, false},
		"several ranks":               {map[string]string{"SLURM_JOB_ID": "1", "CNT_JOB_ID": "1", "CNT_NRANK": "4"}, true},
		"one rank":                    {map[string]string{"SLURM_JOB_ID": "1", "CNT_JOB_ID": "1", "CNT_NRANK": "1"}, false},
		"exports of another job":      {map[string]string{"SLURM_JOB_ID": "2", "CNT_JOB_ID": "1", "CNT_NRANK": "4"}, false},
		"started without condatainer": {map[string]string{"SLURM_JOB_ID": "1", "SLURM_NTASKS": "4"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			testenv.ClearJobEnvFor(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if got := InMultiRankJob(); got != tc.want {
				t.Errorf("InMultiRankJob = %v, want %v", got, tc.want)
			}
		})
	}
}

// A script run in place gets its CPUs and memory, and no rank variable.
func TestRunEnvVars(t *testing.T) {
	testenv.ClearJobEnvFor(t)
	rs := &model.ResourceSpec{Nodes: 2, Ranks: 8, RanksPerNode: 4, CpusPerRank: 2, MemPerNodeMB: 16384}
	got := map[string]string{}
	for _, kv := range RunEnvVars(rs, false) {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = v
	}
	want := map[string]string{
		"NCPU": "2", "CNT_NCPU": "2", "MEM": "4096", "CNT_MEM": "4096", "MEM_GB": "4", "CNT_MEM_GB": "4",
		"OMP_NUM_THREADS": "2",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	for _, k := range []string{"NRANK", "NNODE", "NRANK_PER_NODE", "CNT_NRANK", "CNT_NNODE", "CNT_NRANK_PER_NODE"} {
		if v, ok := got[k]; ok {
			t.Errorf("%s = %q is set; the rank variables belong to the job script header", k, v)
		}
	}
}

// OMP_NUM_THREADS is a default: a value that is set stays, unless the caller forces it.
func TestRunEnvVarsKeepsThreads(t *testing.T) {
	rs := &model.ResourceSpec{CpusPerRank: 4}
	threads := func(env []string) string {
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, "OMP_NUM_THREADS="); ok {
				return v
			}
		}
		return ""
	}
	testenv.ClearJobEnvFor(t)
	if got := threads(RunEnvVars(rs, false)); got != "4" {
		t.Errorf("unset: OMP_NUM_THREADS = %q, want 4", got)
	}
	t.Setenv("OMP_NUM_THREADS", "16")
	if got := threads(RunEnvVars(rs, false)); got != "" {
		t.Errorf("set: OMP_NUM_THREADS = %q, want it left alone", got)
	}
	if got := threads(RunEnvVars(rs, true)); got != "4" {
		t.Errorf("forced: OMP_NUM_THREADS = %q, want 4", got)
	}
}

// A job with more than one rank gets OMP_NUM_THREADS when it is unset, from the CPUs of one rank, and nothing else.
func TestMultiRankEnvVars(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		want []string
	}{
		{"already set", map[string]string{"SLURM_JOB_ID": "1", "CNT_JOB_ID": "1", "OMP_NUM_THREADS": "8", "CNT_NCPU": "2"}, nil},
		{"from the CondaTainer header", map[string]string{"SLURM_JOB_ID": "1", "CNT_JOB_ID": "1", "CNT_NCPU": "2"}, []string{"OMP_NUM_THREADS=2"}},
		{"nothing known", nil, []string{"OMP_NUM_THREADS=1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testenv.ClearJobEnvFor(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			got := MultiRankEnvVars()
			if strings.Join(got, " ") != strings.Join(tc.want, " ") {
				t.Errorf("MultiRankEnvVars = %v, want %v", got, tc.want)
			}
		})
	}
}

// A process with no active scheduler, such as a container in a job, reads the variables of the scheduler whose job it is in.
func TestCurrentJobResourcesWithoutAnActiveScheduler(t *testing.T) {
	ClearActiveScheduler()
	t.Cleanup(ClearActiveScheduler)
	testenv.ClearJobEnvFor(t)
	t.Setenv("SLURM_JOB_ID", "1")
	t.Setenv("SLURM_CPUS_PER_TASK", "4")
	t.Setenv("SLURM_MEM_PER_NODE", "8192")
	res := CurrentJobResources()
	if res == nil || res.CpusPerRank != 4 || res.MemPerNodeMB != 8192 {
		t.Fatalf("got %+v, want 4 CPUs and 8192 MB from the SLURM variables", res)
	}

	testenv.ClearJobEnvFor(t)
	if res := CurrentJobResources(); res != nil {
		t.Fatalf("got %+v outside a job", res)
	}
}

// HTCondor hides its devices behind CUDA_VISIBLE_DEVICES=10000, which is no GPU count.
func TestExportsTakeTheGpusFromTheJobsScheduler(t *testing.T) {
	testenv.ClearJobEnvFor(t)
	path := filepath.Join(t.TempDir(), ".job.ad")
	if err := os.WriteFile(path, []byte("GpusProvisioned = 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("_CONDOR_JOB_AD", path)
	t.Setenv("CUDA_VISIBLE_DEVICES", "10000")
	t.Setenv("CNT_JOB_ID", path)
	t.Setenv("CNT_NCPU", "2")
	if res := resourcesFromExports(); res == nil || res.Gpu != nil {
		t.Errorf("resourcesFromExports = %+v", res)
	}
}

// Only a scheduler that gives memory to a node leaves its ranks to share it.
func TestRanksShareMemOnlyWithNoNodeCount(t *testing.T) {
	free := &model.ResourceSpec{Ranks: 4, CpusPerRank: 1, MemPerNodeMB: 800}
	for _, c := range []struct {
		kind model.SchedulerType
		rs   *model.ResourceSpec
		want bool
	}{
		{model.SchedulerSLURM, free, true},
		{model.SchedulerLSF, free, true},
		{model.SchedulerPBS, free, false}, // each rank is a chunk with its own memory
		{model.SchedulerSLURM, &model.ResourceSpec{Nodes: 1, Ranks: 4, MemPerNodeMB: 800}, false},
		{model.SchedulerSLURM, &model.ResourceSpec{Ranks: 4, MemPerCpuMB: 800}, false},
		{model.SchedulerSLURM, &model.ResourceSpec{Ranks: 1, MemPerNodeMB: 800}, false},
	} {
		SetActiveScheduler(KindOf(c.kind).Open("/bin/true"))
		t.Cleanup(ClearActiveScheduler)
		if got := RanksShareMem(c.rs); got != c.want {
			t.Errorf("%s, %+v: %v, want %v", c.kind, *c.rs, got, c.want)
		}
	}
}
