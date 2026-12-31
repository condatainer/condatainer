// Package slurm is the Slurm scheduler.
package slurm

import (
	"os"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/settings"
)

// Kind is what is known of Slurm.
var Kind = &model.Kind{
	Type:   model.SchedulerSLURM,
	Submit: "sbatch",
	Open:   func(bin string) model.Client { return newSlurmClient(bin) },
	Env:    jobenv.Slurm,

	JobID:        func() string { return os.Getenv(jobenv.Slurm.JobID) },
	ParseID:      parseSlurmJobID,
	Resources:    slurmJobResources,
	JobIDExpr:    "${" + jobenv.Slurm.JobID + "}",
	NodeNameExpr: "${SLURMD_NODENAME}",

	MultiRank:   true,
	StopSignals: []string{"TERM", "INT"},

	Read:   parseSlurm,
	Prefix: "#SBATCH",
	ControlFlags: map[string][]string{
		"#NAME":      {"--job-name", "-J"},
		"#OUTPUT":    {"--output", "-o"},
		"#ERROR":     {"--error", "-e"},
		"#PARTITION": {"--partition", "-p"},
		"#ACCOUNT":   {"--account", "-A"},
	},
	Dependencies: []string{model.DependencyAfterOK, model.DependencyAfterNotOK, model.DependencyAfterAny},
	Script: model.ScriptParts{
		Ext: ".sbatch", Directives: slurmDirectives, Begin: slurmEmptyLog, MemVar: slurmMemVar, NodeRanks: slurmNodeRanks,
		JobID: "$SLURM_JOB_ID", ArrayJobID: "$SLURM_ARRAY_JOB_ID", ArrayIndex: "$SLURM_ARRAY_TASK_ID",
	},
}

var emitMem = settings.Bool("scheduler.slurm.emit_mem",

	settings.Default(true), settings.Order(10),
	settings.Help("Write --mem or --mem-per-cpu in generated Slurm scripts. Turn off where memory is not a scheduled resource."))

// slurmMemVar is the variable with the memory of a job that asked for rs, which SBATCH_MEM_PER_NODE or SBATCH_MEM_PER_CPU of the submitting shell can change.
//   - It has the form of the request. A job submitted in another job can also have the other one, with the memory of the outer job.
//   - A script written without its memory has none that is sure to be its own.
func slurmMemVar(rs *model.ResourceSpec) string {
	switch {
	case !emitMem.Get():
		return ""
	case rs.CpuShareMB() > 0:
		return "SLURM_MEM_PER_CPU"
	case rs.GetMemPerNodeMB() > 0:
		return "SLURM_MEM_PER_NODE"
	}
	return ""
}

// slurmNodeRanks lists the ranks on each node, from a value such as "8(x2),4".
func slurmNodeRanks(*model.ResourceSpec, model.Host) string { return "${SLURM_TASKS_PER_NODE//,/ }" }

// slurmJobResources reads allocated resources from SLURM environment variables.
//   - Fields with value 0 were not exposed by SLURM.
//   - SLURM_CPUS_PER_TASK is set only when the job asked for CPUs per task.
//   - SLURM_MEM_PER_CPU and SLURM_MEM_PER_NODE (MB) follow --mem-per-cpu and --mem. A job with both reads per CPU, which a per-node figure SLURM derives can disagree with.
//   - https://slurm.schedmd.com/sbatch.html#SECTION_OUTPUT-ENVIRONMENT-VARIABLES
func slurmJobResources() *model.ResourceSpec {
	if _, ok := os.LookupEnv(jobenv.Slurm.Job); !ok {
		return nil
	}
	res := &model.ResourceSpec{}
	if v := jobenv.Int("SLURM_CPUS_PER_TASK"); v != nil {
		res.CpusPerRank = *v
	}
	if v := jobenv.Int64("SLURM_MEM_PER_CPU"); v != nil {
		res.MemPerCpuMB = *v
	} else if v := jobenv.Int64("SLURM_MEM_PER_NODE"); v != nil {
		res.MemPerNodeMB = *v
	}
	res.Gpu = model.CudaGpus()
	return res
}
