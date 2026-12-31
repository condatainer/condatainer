package jobscript

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/scheduler/schedulertest"
	"github.com/condatainer/condatainer/internal/testenv"
)

func TestWriteResourceExports(t *testing.T) {
	var b strings.Builder
	writeResourceExports(&b, schedulertest.HybridSpec(), "SLURM_JOB_ID")
	got := b.String()
	for _, want := range []string{
		"export NNODE=2\n", "export CNT_NNODE=2\n",
		"export NRANK=8\n", "export CNT_NRANK=8\n",
		"export NRANK_PER_NODE=4\n", "export CNT_NRANK_PER_NODE=4\n",
		"export NCPU=2\n", "export CNT_NCPU=2\n",
		"export MEM=4096\n", "export CNT_MEM=4096\n",
		"export MEM_GB=4\n", "export CNT_MEM_GB=4\n",
		"export CNT_JOB_ID=\"$SLURM_JOB_ID\"\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("exports missing %q\n%s", want, got)
		}
	}
	if strings.Contains(got, "OMP_NUM_THREADS") {
		t.Errorf("a job script exports OMP_NUM_THREADS, which the run in the job sets when it is unset\n%s", got)
	}
}

// The unset line names every variable the exports can write, and comes before them.
func TestWriteResourceExportsUnsetsFirst(t *testing.T) {
	var b strings.Builder
	writeResourceExports(&b, schedulertest.HybridSpec(), "SLURM_JOB_ID")
	got := b.String()
	line, _, _ := strings.Cut(got, "\n")
	if !strings.HasPrefix(line, "unset ") {
		t.Fatalf("the first line is %q, want an unset line", line)
	}
	unset := strings.Fields(line)[1:]
	for _, kv := range ResourceEnvVars(schedulertest.HybridSpec()) {
		name, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(unset, name) {
			t.Errorf("%s is exported but not unset", name)
		}
		if strings.Index(got, "export "+kv) < len(line) {
			t.Errorf("%s is exported before the unset line", name)
		}
	}
	if slices.Contains(unset, "OMP_NUM_THREADS") {
		t.Error("OMP_NUM_THREADS is unset, which the scheduler may have set for the job")
	}
}

func TestLoginNode(t *testing.T) {
	t.Run("a recorded value wins", func(t *testing.T) {
		testenv.ClearJobEnvFor(t)
		t.Setenv(LoginNodeVar, "login02")
		if got := LoginNode(); got != "login02" {
			t.Errorf("LoginNode = %q, want login02", got)
		}
	})
	t.Run("a recorded value wins in a job", func(t *testing.T) {
		testenv.ClearJobEnvFor(t)
		t.Setenv("SLURM_JOB_ID", "1")
		t.Setenv(LoginNodeVar, "login02")
		if got := LoginNode(); got != "login02" {
			t.Errorf("LoginNode = %q, want login02", got)
		}
	})
	t.Run("a value that is not a host name is ignored", func(t *testing.T) {
		testenv.ClearJobEnvFor(t)
		t.Setenv("SLURM_JOB_ID", "1")
		t.Setenv(LoginNodeVar, "a b;c")
		if got := LoginNode(); got != "" {
			t.Errorf("LoginNode = %q, want none", got)
		}
	})
	t.Run("outside a job it is this node", func(t *testing.T) {
		testenv.ClearJobEnvFor(t)
		t.Setenv(LoginNodeVar, "")
		os.Unsetenv(LoginNodeVar)
		host, err := os.Hostname()
		if err != nil || model.ValidateNodeName(host) != nil {
			t.Skipf("hostname %q is not a plain host name", host)
		}
		if got := LoginNode(); got != host {
			t.Errorf("LoginNode = %q, want %q", got, host)
		}
	})
	t.Run("in a job with none recorded it is empty", func(t *testing.T) {
		testenv.ClearJobEnvFor(t)
		t.Setenv("SLURM_JOB_ID", "1")
		t.Setenv(LoginNodeVar, "")
		os.Unsetenv(LoginNodeVar)
		if got := LoginNode(); got != "" {
			t.Errorf("LoginNode = %q, want none", got)
		}
	})
}

func TestResourceEnvVars(t *testing.T) {
	tests := []struct {
		name     string
		rs       *model.ResourceSpec
		wantVars map[string]string
	}{
		{
			name: "OpenMP: 1 task, 8 CPUs, 32GB per node",
			rs: &model.ResourceSpec{
				Nodes:        1,
				Ranks:        1,
				RanksPerNode: 1,
				CpusPerRank:  8,
				MemPerNodeMB: 32768,
			},
			wantVars: map[string]string{
				"NNODE":          "1",
				"NRANK":          "1",
				"NCPU":           "8",
				"NRANK_PER_NODE": "1",
				"MEM":            "32768", // 32768 / 1 task
				"MEM_GB":         "32",
			},
		},
		{
			name: "MPI: 2 nodes, 16 tasks, 8 tasks/node, 1 CPU/task, 4GB per CPU",
			rs: &model.ResourceSpec{
				Nodes:        2,
				Ranks:        16,
				RanksPerNode: 8,
				CpusPerRank:  1,
				MemPerCpuMB:  4096,
			},
			wantVars: map[string]string{
				"NNODE":          "2",
				"NRANK":          "16",
				"NCPU":           "1",
				"NRANK_PER_NODE": "8",
				"MEM":            "4096", // 4096 * 1 CPU/task
				"MEM_GB":         "4",
			},
		},
		{
			name: "Hybrid: 2 nodes, 8 tasks, 4 tasks/node, 4 CPUs/task, 64GB per node",
			rs: &model.ResourceSpec{
				Nodes:        2,
				Ranks:        8,
				RanksPerNode: 4,
				CpusPerRank:  4,
				MemPerNodeMB: 65536,
			},
			wantVars: map[string]string{
				"NNODE":          "2",
				"NRANK":          "8",
				"NCPU":           "4",
				"NRANK_PER_NODE": "4",
				"MEM":            "16384", // 65536 / 4 tasks/node
				"MEM_GB":         "16",
			},
		},
		{
			name: "Manually-constructed spec with Nodes but no RanksPerNode",
			rs: &model.ResourceSpec{
				Nodes:        2, // Nodes specified
				Ranks:        7,
				RanksPerNode: 0, // Free distribution (manual edge case; parsing would set this to 4)
				CpusPerRank:  1,
				MemPerCpuMB:  8192,
			},
			wantVars: map[string]string{
				"NNODE":  "2",
				"NRANK":  "7",
				"NCPU":   "1",
				"MEM":    "8192", // 8192 * 1 CPU/task
				"MEM_GB": "8",
			},
		},
		{
			name: "Free-Distribution MPI without Nodes: 7 tasks only, no node info, 1 CPU/task, 8GB per CPU",
			rs: &model.ResourceSpec{
				Nodes:        0, // Not set - no node info
				Ranks:        7,
				RanksPerNode: 0, // Free distribution
				CpusPerRank:  1,
				MemPerCpuMB:  8192,
			},
			wantVars: map[string]string{
				"NNODE":  "1", // Defaults to 1
				"NRANK":  "7",
				"NCPU":   "1",
				"MEM":    "8192", // 8192 * 1 CPU/task
				"MEM_GB": "8",
			},
		},
		{
			name: "OpenMP with MemPerCpuMB: Nodes=0, 1 task, 16 CPUs, 2GB per CPU",
			rs: &model.ResourceSpec{
				Nodes:        0, // Not set - single node implied
				Ranks:        1,
				RanksPerNode: 1,
				CpusPerRank:  16,
				MemPerCpuMB:  2048,
			},
			wantVars: map[string]string{
				"NNODE":          "1", // Defaults to 1
				"NRANK":          "1",
				"NCPU":           "16",
				"NRANK_PER_NODE": "1",
				"MEM":            "32768", // 2048 * 16 CPUs/task
				"MEM_GB":         "32",
			},
		},
		{
			name: "No memory specified",
			rs: &model.ResourceSpec{
				Nodes:        2,
				Ranks:        8,
				RanksPerNode: 4,
				CpusPerRank:  2,
			},
			wantVars: map[string]string{
				"NNODE":          "2",
				"NRANK":          "8",
				"NCPU":           "2",
				"NRANK_PER_NODE": "4",
			},
		},
		{
			name: "Minimal defaults: nil ResourceSpec",
			rs:   nil,
			wantVars: map[string]string{
				"NNODE": "1",
				"NRANK": "1",
				"NCPU":  "1",
			},
		},
		{
			name: "Ranks from topology: 2 nodes, 4 tasks/node (Ranks not set)",
			rs: &model.ResourceSpec{
				Nodes:        2,
				RanksPerNode: 4,
				CpusPerRank:  2,
			},
			wantVars: map[string]string{
				"NNODE":          "2",
				"NRANK":          "8", // 2 * 4
				"NCPU":           "2",
				"NRANK_PER_NODE": "4",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			envVars := ResourceEnvVars(tt.rs)

			// Convert slice to map for easier checking
			gotMap := make(map[string]string)
			for _, env := range envVars {
				parts := strings.SplitN(env, "=", 2)
				if len(parts) == 2 {
					gotMap[parts[0]] = parts[1]
				}
			}

			// Check expected variables exist with correct values, and that each has a CNT_ copy
			// with the same value.
			if v, exists := gotMap["OMP_NUM_THREADS"]; exists {
				t.Errorf("OMP_NUM_THREADS = %q is set; only a run sets it", v)
			}
			for key, wantVal := range tt.wantVars {
				names := []string{key, "CNT_" + key}
				for _, name := range names {
					gotVal, exists := gotMap[name]
					if !exists {
						t.Errorf("Expected variable %s not found in output", name)
						continue
					}
					if gotVal != wantVal {
						t.Errorf("Variable %s = %q; want %q", name, gotVal, wantVal)
					}
				}
			}

			// Variables the spec cannot fill are left out, not defaulted.
			for _, key := range []string{"NRANK_PER_NODE", "MEM", "MEM_GB"} {
				if _, want := tt.wantVars[key]; !want {
					for _, name := range []string{key, "CNT_" + key} {
						if v, exists := gotMap[name]; exists {
							t.Errorf("Variable %s = %q is set; want it absent", name, v)
						}
					}
				}
			}

		})
	}
}

func TestGivenMemReplacesTheScripts(t *testing.T) {
	perNode := &model.ResourceSpec{CpusPerRank: 2, MemPerNodeMB: 4096}
	ranks := &model.ResourceSpec{Nodes: 1, RanksPerNode: 4, CpusPerRank: 2, MemPerNodeMB: 4096}
	perCpu := &model.ResourceSpec{CpusPerRank: 2, MemPerCpuMB: 1024}
	free := &model.ResourceSpec{Ranks: 10, CpusPerRank: 2, MemPerNodeMB: 4096}
	for _, c := range []struct {
		name  string
		rs    *model.ResourceSpec
		given string
		nodes string
		want  string
	}{
		{"for a node", perNode, "2048", "", "2048 2 2048 2"},
		{"for a node of 4 ranks", ranks, "8192", "1", "2048 2 2048 2"},
		{"for a CPU", perCpu, "2048", "", "4096 4 4096 4"},
		{"none", perNode, "", "", "4096 4 4096 4"},
		{"no number", perNode, "all", "", "4096 4 4096 4"},
		{"shared on nodes that differ", free, "8192", "2 4(x2) 1", "2048 2 2048 2"},
		{"shared, with the script's memory", free, "", "2 2", "2048 2 2048 2"},
		{"shared on nodes that are not known", free, "", "", "409 0 409 0"},
	} {
		var script strings.Builder
		script.WriteString("set -u\n")
		writeResourceExports(&script, c.rs, "GIVEN")
		writeGivenMem(&script, c.rs, "GIVEN", "$NODES")
		script.WriteString("echo $MEM $MEM_GB $CNT_MEM $CNT_MEM_GB\n")
		cmd := exec.Command("bash", "-c", script.String())
		cmd.Env = append(os.Environ(), "GIVEN="+c.given, "NODES="+c.nodes)
		out, err := cmd.CombinedOutput()
		if got := strings.TrimSpace(string(out)); err != nil || got != c.want {
			t.Errorf("%s: %q, %v, want %q", c.name, got, err, c.want)
		}
	}
}
