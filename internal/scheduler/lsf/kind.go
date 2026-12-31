// Package lsf is the IBM Spectrum LSF scheduler.
package lsf

import (
	"os"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// Kind is what is known of LSF.
var Kind = &model.Kind{
	Type:   model.SchedulerLSF,
	Submit: "bsub",
	Open:   func(bin string) model.Client { return newLsfClient(bin) },
	Env:    jobenv.LSF,

	JobID:        func() string { return os.Getenv(jobenv.LSF.JobID) },
	ParseID:      parseLsfJobID,
	Resources:    lsfJobResources,
	JobIDExpr:    "${" + jobenv.LSF.JobID + "}",
	NodeNameExpr: "${LSB_HOSTS%% *}",

	MultiRank: true, LogsIntoFolder: true,
	StopSignals: []string{"TERM", "INT", "USR2"}, // USR2 says the time limit is reached

	Read:   parseLsf,
	Prefix: "#BSUB",
	ControlFlags: map[string][]string{
		"#NAME":      {"-J"},
		"#OUTPUT":    {"-o"},
		"#ERROR":     {"-e"},
		"#PARTITION": {"-q"},
		"#ACCOUNT":   {"-P"},
	},
	Dependencies: []string{model.DependencyAfterOK, model.DependencyAfterNotOK, model.DependencyAfterAny},
	Script: model.ScriptParts{
		Ext: ".lsf", Directives: lsfDirectives, NodeRanks: lsfNodeRanks,
		JobID: "$LSB_JOBID", ArrayJobID: "$LSB_JOBID", ArrayIndex: "$LSB_JOBINDEX",
	},
}

// lsfNodeRanks lists the ranks on each host, from pairs such as "n1 8 n2 4". A site that reserves memory for each task has none to share.
func lsfNodeRanks(_ *model.ResourceSpec, h model.Host) string {
	if lsfReservesPerTask(h) {
		return ""
	}
	return "$(set -- $LSB_MCPU_HOSTS; while [ $# -gt 1 ]; do echo $2; shift 2; done)"
}

// lsfJobResources reads the allocated resources from LSF environment variables.
//   - CpusPerRank is not set. The slot count does not tell one rank with 4 CPUs from 4 ranks with one.
//   - LSF sets no variable with a running job's memory, so it is not set.
//   - A job CondaTainer submitted also exports its geometry, which CurrentJobResources reads first.
//   - https://www.ibm.com/docs/en/spectrum-lsf/10.1.0?topic=variables-environment-set-job-execution
func lsfJobResources() *model.ResourceSpec {
	if _, ok := os.LookupEnv(jobenv.LSF.Job); !ok {
		return nil
	}
	return &model.ResourceSpec{Gpu: model.CudaGpus()}
}
