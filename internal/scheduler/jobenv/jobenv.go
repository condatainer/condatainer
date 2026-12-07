// Package jobenv names the variables of a job's environment: the ones each scheduler sets, and the resource variables a CondaTainer job script exports.
package jobenv

import (
	"slices"
	"strings"
)

// cntPrefix starts the copy of each resource variable a CondaTainer job script exports.
const cntPrefix = "CNT_"

// Resources are the resource variables a CondaTainer job script exports, each also with the CNT_ prefix.
var Resources = []string{"NNODE", "NRANK", "NCPU", "NRANK_PER_NODE", "MEM", "MEM_GB"}

// Scheduler names the variables of one scheduler's jobs.
type Scheduler struct {
	Prefixes []string // start the names it sets in a job or reads at submission
	Job      string   // is set in every job
	JobID    string   // holds the job ID, "" when the ID is not in a variable
	TmpDir   string   // holds the job's node-local temporary directory
}

var (
	Slurm = Scheduler{
		Prefixes: []string{"SLURM_", "SBATCH_", "SALLOC_", "SRUN_"},
		Job:      "SLURM_JOB_ID", JobID: "SLURM_JOB_ID", TmpDir: "SLURM_TMPDIR",
	}
	PBS = Scheduler{
		Prefixes: []string{"PBS_"},
		Job:      "PBS_JOBID", JobID: "PBS_JOBID", TmpDir: "PBS_TMPDIR",
	}
	LSF = Scheduler{
		Prefixes: []string{"LSB_"},
		Job:      "LSB_JOBID", JobID: "LSB_JOBID", TmpDir: "LSF_TMPDIR",
	}
	// HTCondor keeps the job ID in the job ad, the file its Job variable names.
	HTCondor = Scheduler{
		Prefixes: []string{"_CONDOR_"},
		Job:      "_CONDOR_JOB_AD", TmpDir: "_CONDOR_SCRATCH_DIR",
	}
)

// Schedulers are every scheduler, in the order a job's variables are looked up.
var Schedulers = []Scheduler{Slurm, PBS, LSF, HTCondor}

// Owner names whose a job variable of this name is: "CondaTainer", "the scheduler", or "" for neither.
//   - A scheduler's names are known by prefix only. The names it sets outside one, such as NCPUS, are never complete, so they are no one's here.
func Owner(name string) string {
	if slices.Contains(Resources, strings.TrimPrefix(name, cntPrefix)) {
		return "CondaTainer"
	}
	for _, s := range Schedulers {
		for _, p := range s.Prefixes {
			if strings.HasPrefix(name, p) {
				return "the scheduler"
			}
		}
	}
	return ""
}
