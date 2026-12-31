// Package model is what every scheduler is described with: its facts, its client, and the jobs and resources they exchange.
package model

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
)

// Kind is what CondaTainer knows of one scheduler type without asking a cluster.
type Kind struct {
	Type   SchedulerType
	Submit string                  // the submit command, the only name scheduler.bin may have
	Refuse func(bin string) error  // why a submit command of this name is another scheduler's, nil when no other has the name
	Open   func(bin string) Client // runs the scheduler's commands, from the absolute path of Submit
	Env    jobenv.Scheduler        // the variables of its jobs

	JobID        func() string                   // the ID of the job this process is in, the one Submit returned, or ""
	Resources    func() *ResourceSpec            // what the job this process is in was given, nil outside one. A field the scheduler does not report is 0
	ParseID      func(text string) (JobID, bool) // reads an ID as the scheduler prints it, false for any other text
	JobIDExpr    string                          // shell text that expands to the job ID in a job
	NodeNameExpr string                          // shell text that expands to the name of the job's node, or to nothing

	MultiRank         bool     // a job can have more than one rank
	LogsIntoFolder    bool     // a log path that is a folder gets a file of the scheduler's own
	StopSignals       []string // the signals that ask a job to stop, as trap names them
	ReadScriptAtStart bool     // each run of a job reads the script file, so a job that may run again needs it

	Ignored func(*ScriptSpecs) []string // a sentence for each request of a job that it has no form for, nil when none is told

	Read          func(path string, lines []string, h Host) (*ScriptSpecs, error) // reads the directives of a script
	ShellSettings func(script *ScriptSpecs) (ShellSettings, error)                // reads what the submit command takes from the shell for a job that asks for script, nil for a scheduler where it is not read
	ReadExt       string                                                          // the only file extension Read reads, "" for every script
	Prefix        string                                                          // starts its directives, "" when a script holds none
	ControlFlags  map[string][]string                                             // the directive flags that set each job control header
	Dependencies  []string                                                        // the Dependency types it can express
	Script        ScriptParts                                                     // what its job scripts add to the shared text
}

// Host is what a reader or a writer of directives knows of the scheduler here.
type Host struct {
	Bin string // the path of its submit command, "" when it is not this machine's scheduler
}

// InsideJob reports whether this process runs in a job of this scheduler.
func (k *Kind) InsideJob() bool {
	_, ok := os.LookupEnv(k.Env.Job)
	return ok
}

// TmpDirVar names the variable of a job's node-local temporary directory.
func (k *Kind) TmpDirVar() string { return k.Env.TmpDir }

// SchedulerType represents the type of job scheduler
type SchedulerType string

const (
	SchedulerUnknown  SchedulerType = ""
	SchedulerSLURM    SchedulerType = "SLURM"
	SchedulerPBS      SchedulerType = "PBS"
	SchedulerLSF      SchedulerType = "LSF"
	SchedulerHTCondor SchedulerType = "HTCondor"
)

// CheckDependencies returns an error for the first dependency the scheduler cannot express, or nil.
// Every Submit calls it first, so an unsupported dependency is refused rather than dropped or downgraded.
func (k *Kind) CheckDependencies(deps []Dependency) error {
	for _, dep := range deps {
		if len(dep.JobIDs) == 0 || slices.Contains(k.Dependencies, dep.Type) {
			continue
		}
		if len(k.Dependencies) == 0 {
			return fmt.Errorf("%s does not support job dependencies; nothing was submitted. Re-run once job(s) %s have finished",
				k.Type, strings.Join(dep.JobIDs, ", "))
		}
		return fmt.Errorf("%s does not support %q dependencies; nothing was submitted", k.Type, dep.Type)
	}
	return nil
}

// ScriptParts is what a scheduler adds to the job script that every scheduler shares.
//   - The IDs and the index are shell text that the job expands.
type ScriptParts struct {
	Ext        string                                   // the extension of the script
	Directives func(*JobSpec, Host) ([]string, error)   // its directives without the prefix, nil when a script holds none
	Begin      func(*JobSpec) string                    // shell lines the script starts with, nil for none
	SubmitFile func(job *JobSpec, script string) []byte // the .sub file that is submitted in place of the script, nil for none
	Exports    func(*ResourceSpec) *ResourceSpec        // the resources the script exports, nil for the job's own
	MemVar     func(*ResourceSpec) string               // the job's variable with the MB it was given, for each CPU or each node as the request is, "" when none is reliable
	NodeRanks  func(*ResourceSpec, Host) string         // shell words with the ranks on each node of the job, for ranks that share the memory of a node. "" when the memory is for each rank
	SetWorkDir bool                                     // the script changes into the working directory, since no directive does

	JobID      string // the ID a job's log shows
	ArrayJobID string // the ID of a whole array, "" when JobID is not one
	ArrayIndex string // the index of an array task
	ArrayLine  string // the task's line in the --array file, counted from 1, "" when it is ArrayIndex
}
