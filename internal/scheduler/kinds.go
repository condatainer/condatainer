package scheduler

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
)

// Kind is what CondaTainer knows of one scheduler type without asking a cluster.
type Kind struct {
	Type   SchedulerType
	submit string                  // the submit command, the only name scheduler.bin may have
	refuse func() error            // why a submit command found here is another scheduler's, nil when it cannot be
	open   func(bin string) Client // runs the scheduler's commands, from the absolute path of submit
	env    jobenv.Scheduler        // the variables of its jobs

	JobID        func() string        // the ID of the job this process is in, the one Submit returned, or ""
	Resources    func() *ResourceSpec // what the job this process is in was given, nil outside one. A field the scheduler does not report is 0
	JobIDExpr    string               // shell text that expands to the job ID in a job
	NodeNameExpr string               // shell text that expands to the name of the job's node, or to nothing

	MultiRank      bool // a job can have more than one rank
	LogsIntoFolder bool // a log path that is a folder gets a file of the scheduler's own

	parse        func(path string, lines []string) (*ScriptSpecs, error)
	parseOnly    string              // the only file extension parse reads, "" for every script
	prefix       string              // starts its directives, "" when a script holds none
	controlFlags map[string][]string // the directive flags that set each job control header
	dependencies []string            // the Dependency types it can express
	script       scriptParts         // what its job scripts add to the shared text
}

// InsideJob reports whether this process runs in a job of this scheduler.
func (k *Kind) InsideJob() bool {
	_, ok := os.LookupEnv(k.env.Job)
	return ok
}

// TmpDirVar names the variable of a job's node-local temporary directory.
func (k *Kind) TmpDirVar() string { return k.env.TmpDir }

// kinds are the schedulers, in the order they are looked for on PATH and in a script.
var kinds = []*Kind{
	{
		Type: SchedulerSLURM, submit: "sbatch", env: jobenv.Slurm,
		open:  func(bin string) Client { return newSlurmClient(bin) },
		JobID: func() string { return os.Getenv(jobenv.Slurm.JobID) }, Resources: slurmJobResources,
		JobIDExpr: "${" + jobenv.Slurm.JobID + "}", NodeNameExpr: "${SLURMD_NODENAME}",
		MultiRank:    true,
		parse:        parseSlurm,
		prefix:       "#SBATCH",
		controlFlags: map[string][]string{"#NAME": {"--job-name", "-J"}, "#OUTPUT": {"--output", "-o"}, "#ERROR": {"--error", "-e"}, "#PARTITION": {"--partition", "-p"}, "#ACCOUNT": {"--account", "-A"}},
		dependencies: []string{DependencyAfterOK, DependencyAfterNotOK, DependencyAfterAny},
		script: scriptParts{
			ext: ".sbatch", directives: slurmDirectives,
			jobID: "$SLURM_JOB_ID", arrayJobID: "$SLURM_ARRAY_JOB_ID", arrayIndex: "$SLURM_ARRAY_TASK_ID",
		},
	},
	{
		Type: SchedulerPBS, submit: "qsub", env: jobenv.PBS,
		refuse: refuseGridEngine,
		open:   func(bin string) Client { return newPbsClient(bin) },
		JobID:  func() string { return os.Getenv(jobenv.PBS.JobID) }, Resources: pbsJobResources,
		JobIDExpr: "${" + jobenv.PBS.JobID + "}", NodeNameExpr: `$(head -n 1 "$PBS_NODEFILE" 2>/dev/null)`,
		MultiRank: true, LogsIntoFolder: true,
		parse:        parsePbs,
		prefix:       "#PBS",
		controlFlags: map[string][]string{"#NAME": {"-N"}, "#OUTPUT": {"-o"}, "#ERROR": {"-e"}, "#PARTITION": {"-q"}, "#ACCOUNT": {"-A"}},
		dependencies: []string{DependencyAfterOK, DependencyAfterNotOK, DependencyAfterAny},
		script: scriptParts{
			ext: ".pbs", directives: pbsDirectives, setWorkDir: true,
			// An array of one task is a plain job, with neither variable.
			jobID: "$PBS_JOBID", arrayJobID: "${PBS_ARRAY_ID:-$PBS_JOBID}", arrayIndex: "${PBS_ARRAY_INDEX:-1}",
		},
	},
	{
		Type: SchedulerLSF, submit: "bsub", env: jobenv.LSF,
		open:  func(bin string) Client { return newLsfClient(bin) },
		JobID: func() string { return os.Getenv(jobenv.LSF.JobID) }, Resources: lsfJobResources,
		JobIDExpr: "${" + jobenv.LSF.JobID + "}", NodeNameExpr: "${LSB_HOSTS%% *}",
		MultiRank: true, LogsIntoFolder: true,
		parse:        parseLsf,
		prefix:       "#BSUB",
		controlFlags: map[string][]string{"#NAME": {"-J"}, "#OUTPUT": {"-o"}, "#ERROR": {"-e"}, "#PARTITION": {"-q"}, "#ACCOUNT": {"-P"}},
		dependencies: []string{DependencyAfterOK, DependencyAfterNotOK, DependencyAfterAny},
		script: scriptParts{
			ext: ".lsf", directives: lsfDirectives,
			jobID: "$LSB_JOBID", arrayJobID: "$LSB_JOBID", arrayIndex: "$LSB_JOBINDEX",
		},
	},
	{
		// A dependency needs DAGMan, which is out of scope, so none is listed.
		Type: SchedulerHTCondor, submit: "condor_submit", env: jobenv.HTCondor,
		open:  func(bin string) Client { return newHTCondorClient(bin) },
		JobID: func() string { return jobAdValue("ClusterId") }, Resources: htcondorJobResources,
		JobIDExpr:    jobAdExpr("ClusterId"),
		NodeNameExpr: `$(sed -n 's/^Machine = "\(.*\)"/\1/p' "$_CONDOR_MACHINE_AD" 2>/dev/null)`,
		parse:        parseHTCondor,
		parseOnly:    ".sub",
		script: scriptParts{
			ext: ".sh", submitFile: htcondorSubmitFile, exports: htcondorSpec,
			jobID: jobAdLabelExpr, arrayIndex: jobAdExpr("ProcId"), arrayLine: "$((" + jobAdExpr("ProcId") + " + 1))",
		},
	},
}

// directives names the scheduler's directives in a note.
func (k *Kind) directives() string { return string(k.Type) + " directives" }

// KindOf is the row of a scheduler type, or nil.
func KindOf(t SchedulerType) *Kind {
	for _, k := range kinds {
		if k.Type == t {
			return k
		}
	}
	return nil
}

// kindOfBin is the scheduler whose submit command bin is, by its file name, or nil.
func kindOfBin(bin string) *Kind {
	for _, k := range kinds {
		if k.submit == filepath.Base(bin) {
			return k
		}
	}
	return nil
}

// validateBin refuses a command that is no scheduler's submit command.
func validateBin(bin string) error {
	if bin == "" || kindOfBin(bin) != nil {
		return nil
	}
	names := make([]string, len(kinds))
	for i, k := range kinds {
		names[i] = k.submit
	}
	last := len(names) - 1
	return fmt.Errorf("%s is not %s or %s", bin, strings.Join(names[:last], ", "), names[last])
}

// refuseGridEngine reports that qsub is Grid Engine's, which sets SGE_ROOT for its users.
func refuseGridEngine() error {
	if _, ok := os.LookupEnv("SGE_ROOT"); ok {
		return fmt.Errorf("%w: Grid Engine", ErrSchedulerUnsupported)
	}
	return nil
}
