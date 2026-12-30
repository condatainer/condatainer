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
	refuse func(bin string) error  // why a submit command of this name is another scheduler's, nil when no other has the name
	open   func(bin string) Client // runs the scheduler's commands, from the absolute path of submit
	env    jobenv.Scheduler        // the variables of its jobs

	JobID        func() string        // the ID of the job this process is in, the one Submit returned, or ""
	Resources    func() *ResourceSpec // what the job this process is in was given, nil outside one. A field the scheduler does not report is 0
	JobIDExpr    string               // shell text that expands to the job ID in a job
	NodeNameExpr string               // shell text that expands to the name of the job's node, or to nothing

	MultiRank      bool // a job can have more than one rank
	LogsIntoFolder bool // a log path that is a folder gets a file of the scheduler's own

	parse        func(path string, lines []string, h Host) (*ScriptSpecs, error)
	parseOnly    string              // the only file extension parse reads, "" for every script
	prefix       string              // starts its directives, "" when a script holds none
	controlFlags map[string][]string // the directive flags that set each job control header
	dependencies []string            // the Dependency types it can express
	script       scriptParts         // what its job scripts add to the shared text
}

// Host is what a reader or a writer of directives knows of the scheduler here.
type Host struct {
	Bin string // the path of its submit command, "" when it is not this machine's scheduler
}

// InsideJob reports whether this process runs in a job of this scheduler.
func (k *Kind) InsideJob() bool {
	_, ok := os.LookupEnv(k.env.Job)
	return ok
}

// TmpDirVar names the variable of a job's node-local temporary directory.
func (k *Kind) TmpDirVar() string { return k.env.TmpDir }

// kinds are the schedulers, in the order they are looked for on PATH and in a script.
// LSF has a qsub of its own, so its bsub is looked for before PBS.
var kinds = []*Kind{slurmKind, lsfKind, pbsKind, htcondorKind}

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

// typeNames are the values of scheduler.type, one for each scheduler.
func typeNames() []string {
	names := make([]string, len(kinds))
	for i, k := range kinds {
		names[i] = strings.ToLower(string(k.Type))
	}
	return names
}

// kindNamed is the scheduler a scheduler.type value names, or nil.
func kindNamed(name string) *Kind {
	for _, k := range kinds {
		if strings.EqualFold(string(k.Type), name) {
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
