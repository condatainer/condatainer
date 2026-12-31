// Package pbs is the PBS scheduler: OpenPBS and PBS Pro.
package pbs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/condatainer/condatainer/internal/scheduler/command"
	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// Kind is what is known of PBS.
var Kind = &model.Kind{
	Type:   model.SchedulerPBS,
	Submit: "qsub",
	Refuse: refuseOtherQsub,
	Open:   func(bin string) model.Client { return newPbsClient(bin) },
	Env:    jobenv.PBS,

	JobID:        func() string { return os.Getenv(jobenv.PBS.JobID) },
	ParseID:      parsePbsJobID,
	Resources:    pbsJobResources,
	JobIDExpr:    "${" + jobenv.PBS.JobID + "}",
	NodeNameExpr: `$(head -n 1 "$PBS_NODEFILE" 2>/dev/null)`,

	MultiRank: true, LogsIntoFolder: true,
	StopSignals: []string{"TERM", "INT"},

	Read:   parsePbs,
	Prefix: "#PBS",
	ControlFlags: map[string][]string{
		"#NAME":      {"-N"},
		"#OUTPUT":    {"-o"},
		"#ERROR":     {"-e"},
		"#PARTITION": {"-q"},
		"#ACCOUNT":   {"-A"},
	},
	Dependencies: []string{model.DependencyAfterOK, model.DependencyAfterNotOK, model.DependencyAfterAny},
	Script: model.ScriptParts{
		Ext: ".pbs", Directives: pbsDirectives, SetWorkDir: true,
		// An array of one task is a plain job, with neither variable.
		JobID: "$PBS_JOBID", ArrayJobID: "${PBS_ARRAY_ID:-$PBS_JOBID}", ArrayIndex: "${PBS_ARRAY_INDEX:-1}",
	},
}

// qsubChecks holds what refuseOtherQsub said of each path, so the command runs once in a process.
var qsubChecks sync.Map

// refuseOtherQsub reports that a qsub is not PBS Pro's or OpenPBS's. LSF, Grid Engine and Torque each have one.
//   - pbs_rstat beside it is only PBS's, and qconf only Grid Engine's, so neither case runs the command.
//   - Any other is asked for its version, which PBS alone answers with pbs_version. Torque answers too, and exits 0.
func refuseOtherQsub(bin string) error {
	if command.Sibling(bin, "pbs_rstat") != "" {
		return nil
	}
	if command.Sibling(bin, "qconf") != "" {
		return fmt.Errorf("%w: %s is Grid Engine's", model.ErrSchedulerUnsupported, bin)
	}
	if known, ok := qsubChecks.Load(bin); ok {
		err, _ := known.(error)
		return err
	}
	var refused error
	out, err := command.Run(context.Background(), "PBS", "get-version", bin, "--version")
	var timeout *model.TimeoutError
	switch text := string(out); {
	case strings.Contains(text, "pbs_version"):
	case errors.As(err, &timeout):
		refused = fmt.Errorf("%w: %s --version did not answer in %s", model.ErrSchedulerUnsupported, bin, timeout.Timeout)
	case strings.HasPrefix(strings.TrimSpace(text), "Version:"):
		refused = fmt.Errorf("%w: %s is Torque's", model.ErrSchedulerUnsupported, bin)
	default:
		refused = fmt.Errorf("%w: %s is not PBS Pro's or OpenPBS's", model.ErrSchedulerUnsupported, bin)
	}
	qsubChecks.Store(bin, refused)
	return refused
}

// pbsJobResources reads allocated resources from PBS environment variables.
//   - Fields with value 0 were not exposed by PBS.
//   - PBS sets no variable with the job's memory, so MemPerNodeMB is never set.
//   - https://github.com/openpbs/openpbs/blob/master/doc/man1/pbs_resources.7B
func pbsJobResources() *model.ResourceSpec {
	if _, ok := os.LookupEnv(jobenv.PBS.Job); !ok {
		return nil
	}
	res := &model.ResourceSpec{}
	// NCPUS is the first select chunk's ompthreads, else its ncpus, which counts every rank on the node.
	// It is the CPUs of one rank for a job with one rank per chunk, such as an interactive allocation, or one that sets ompthreads.
	// A script CondaTainer generated exports the CPUs of one rank as NCPU, which CurrentJobResources reads first.
	// https://help.altair.com/2024.1.0/PBS%20Professional/PBSUserGuide2024.1.pdf#page=119
	if v := jobenv.Int("NCPUS"); v != nil {
		res.CpusPerRank = *v
	}

	res.Gpu = model.CudaGpus()
	return res
}
