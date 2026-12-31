package slurm

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/scheduler/schedulertest"
)

func TestShellSettings(t *testing.T) {
	gpu := func(n int) *model.GpuSpec { return &model.GpuSpec{Type: "gpu", Count: n} }
	for _, c := range []struct {
		name  string
		env   string
		flags []string
		nodes int
		want  model.ResourceSpec // over 100 MB, 10 minutes and one GPU
	}{
		{"nothing", "", nil, 1, model.ResourceSpec{MemPerNodeMB: 100, Time: 10 * time.Minute, Gpu: gpu(1)}},
		{"time", "SBATCH_TIMELIMIT=1:00:00", nil, 1, model.ResourceSpec{MemPerNodeMB: 100, Time: time.Hour, Gpu: gpu(1)}},
		{"no time limit", "SBATCH_TIMELIMIT=UNLIMITED", nil, 1, model.ResourceSpec{MemPerNodeMB: 100, Gpu: gpu(1)}},
		{"memory of a node", "SBATCH_MEM_PER_NODE=2G", nil, 1, model.ResourceSpec{MemPerNodeMB: 2048, Time: 10 * time.Minute, Gpu: gpu(1)}},
		{"all memory", "SBATCH_MEM_PER_NODE=0", nil, 1, model.ResourceSpec{Time: 10 * time.Minute, Gpu: gpu(1)}},
		{"memory of a CPU", "SBATCH_MEM_PER_CPU=50", nil, 1, model.ResourceSpec{MemPerCpuMB: 50, Time: 10 * time.Minute, Gpu: gpu(1)}},
		{"memory of a CPU, script has it for a node", "SBATCH_MEM_PER_CPU=50", []string{"--mem=100"}, 1, model.ResourceSpec{MemPerNodeMB: 100, Time: 10 * time.Minute, Gpu: gpu(1)}},
		{"GPUs of a node", "SBATCH_GPUS_PER_NODE=2", nil, 2, model.ResourceSpec{Nodes: 2, MemPerNodeMB: 100, Time: 10 * time.Minute, Gpu: gpu(2)}},
		{"GPUs of all nodes", "SBATCH_GPUS=4", nil, 2, model.ResourceSpec{Nodes: 2, MemPerNodeMB: 100, Time: 10 * time.Minute, Gpu: gpu(2)}},
		{"GPUs as a gres", "SBATCH_GRES=gpu:3", nil, 1, model.ResourceSpec{MemPerNodeMB: 100, Time: 10 * time.Minute, Gpu: gpu(3)}},
		{"another gres", "SBATCH_GRES=lscratch:3", nil, 1, model.ResourceSpec{MemPerNodeMB: 100, Time: 10 * time.Minute, Gpu: gpu(1)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if name, value, ok := strings.Cut(c.env, "="); ok {
				t.Setenv(name, value)
			}
			rs := &model.ResourceSpec{MemPerNodeMB: 100, Time: 10 * time.Minute, Gpu: gpu(1)}
			if c.nodes > 1 {
				rs.Nodes = c.nodes
			}
			shell, err := slurmShellSettings(&model.ScriptSpecs{Spec: rs, RawFlags: c.flags})
			if err != nil {
				t.Fatal(err)
			}
			shell.ApplyResources(rs)
			if rs.Gpu != nil {
				rs.Gpu.Raw = ""
			}
			if !reflect.DeepEqual(*rs, c.want) {
				t.Errorf("%s: %+v (%+v), want %+v (%+v)", c.env, *rs, rs.Gpu, c.want, c.want.Gpu)
			}
		})
	}
}

func TestShellSettingThatDoesNotReadIsNamed(t *testing.T) {
	for name, value := range map[string]string{"SBATCH_TIMELIMIT": "soon", "SBATCH_MEM_PER_NODE": "lots", "SBATCH_GPUS": "3"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, value)
			_, err := slurmShellSettings(&model.ScriptSpecs{Spec: &model.ResourceSpec{Nodes: 2}})
			if err == nil || !strings.Contains(err.Error(), name+"="+value) {
				t.Errorf("error = %v, want it to name %s=%s", err, name, value)
			}
		})
	}
}

// The header of a job is what the job gets, whatever the shell sets.
func TestSubmitPutsTheHeaderOverTheShell(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "job.sbatch")
	text := "#!/bin/bash\n#SBATCH --time=0\n#SBATCH --job-name=mine\n#SBATCH --output=\"/a b/log\"\n#SBATCH --time=1:00:00\n#SBATCH --gpus-per-node=1\ntrue\n"
	if err := os.WriteFile(script, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"SBATCH_OUTPUT": "other", "SBATCH_TIMELIMIT": "5", "SBATCH_PARTITION": "main", "SBATCH_GPUS": "2", "SBATCH_GRES": "lscratch:1", "SBATCH_QOS": "high",
	} {
		t.Setenv(name, value)
	}
	said := filepath.Join(dir, "said")
	s := newSlurmClient(schedulertest.FakeTool(t, `printf '%s\n' "$@" >'`+said+`'; env | grep ^SBATCH_ | sort >>'`+said+`'; echo Submitted batch job 7`))
	if _, err := s.Submit(t.Context(), script, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(said)
	want := "--output=/a b/log\n--time=1:00:00\n" + script + "\nSBATCH_GRES=lscratch:1\nSBATCH_OUTPUT=other\nSBATCH_PARTITION=main\nSBATCH_QOS=high\nSBATCH_TIMELIMIT=5\n"
	if string(got) != want {
		t.Errorf("sbatch got\n%s\nwant\n%s", got, want)
	}
}

// SBATCH_GPUS stays the number of the whole job when Slurm chooses the nodes.
func TestShellGpusOfFreeRanksAreForTheJob(t *testing.T) {
	t.Setenv("SBATCH_GPUS", "3")
	for want, spec := range map[model.GpuShare]*model.ResourceSpec{model.GpuPerJob: {Ranks: 4}, model.GpuPerNode: {Nodes: 1, Ranks: 4}} {
		s, err := slurmShellSettings(&model.ScriptSpecs{Spec: spec})
		if err != nil || s.Resources.Gpu.Count != 3 || s.Resources.Gpu.Per != want {
			t.Errorf("%+v: %+v, %v; want 3 GPUs with share %d", spec, s.Resources.Gpu, err, want)
		}
	}
}
