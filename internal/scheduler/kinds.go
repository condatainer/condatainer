package scheduler

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
)

// kind is what CondaTainer knows of one scheduler type without asking a cluster.
type kind struct {
	name   SchedulerType
	submit string                     // the submit command, the only name scheduler.bin may have
	refuse func() error               // why a submit command found here is another scheduler's, nil when it cannot be
	open   func(bin string) Scheduler // runs the scheduler's commands, from the absolute path of submit
	env    jobenv.Scheduler           // the variables of its jobs
	used   func() *ResourceSpec       // the resources of the job this process is in

	parse        func(path string, lines []string) (*ScriptSpecs, error)
	parseOnly    string              // the only file extension parse reads, "" for every script
	prefix       string              // starts its directives, "" when a script holds none
	controlFlags map[string][]string // the directive flags that set each job control header
	dependencies []string            // the Dependency types it can express
}

// kinds are the schedulers, in the order they are looked for on PATH and in a script.
var kinds = []*kind{
	{
		name: SchedulerSLURM, submit: "sbatch", env: jobenv.Slurm,
		open: func(bin string) Scheduler { return NewSlurmScheduler(bin) },
		used: func() *ResourceSpec { return (&SlurmScheduler{}).GetJobResources() },
		parse: func(path string, lines []string) (*ScriptSpecs, error) {
			return newSlurmParser().readLines(path, lines)
		},
		prefix:       "#SBATCH",
		controlFlags: map[string][]string{"#NAME": {"--job-name", "-J"}, "#OUTPUT": {"--output", "-o"}, "#ERROR": {"--error", "-e"}, "#PARTITION": {"--partition", "-p"}, "#ACCOUNT": {"--account", "-A"}},
		dependencies: []string{DependencyAfterOK, DependencyAfterNotOK, DependencyAfterAny},
	},
	{
		name: SchedulerPBS, submit: "qsub", env: jobenv.PBS,
		refuse:       refuseGridEngine,
		open:         func(bin string) Scheduler { return NewPbsScheduler(bin) },
		used:         func() *ResourceSpec { return (&PbsScheduler{}).GetJobResources() },
		parse:        func(path string, lines []string) (*ScriptSpecs, error) { return newPbsParser().readLines(path, lines) },
		prefix:       "#PBS",
		controlFlags: map[string][]string{"#NAME": {"-N"}, "#OUTPUT": {"-o"}, "#ERROR": {"-e"}, "#PARTITION": {"-q"}, "#ACCOUNT": {"-A"}},
		dependencies: []string{DependencyAfterOK, DependencyAfterNotOK, DependencyAfterAny},
	},
	{
		name: SchedulerLSF, submit: "bsub", env: jobenv.LSF,
		open:         func(bin string) Scheduler { return NewLsfScheduler(bin) },
		used:         func() *ResourceSpec { return (&LsfScheduler{}).GetJobResources() },
		parse:        func(path string, lines []string) (*ScriptSpecs, error) { return newLsfParser().readLines(path, lines) },
		prefix:       "#BSUB",
		controlFlags: map[string][]string{"#NAME": {"-J"}, "#OUTPUT": {"-o"}, "#ERROR": {"-e"}, "#PARTITION": {"-q"}, "#ACCOUNT": {"-P"}},
		dependencies: []string{DependencyAfterOK, DependencyAfterNotOK, DependencyAfterAny},
	},
	{
		// A dependency needs DAGMan, which is out of scope, so none is listed.
		name: SchedulerHTCondor, submit: "condor_submit", env: jobenv.HTCondor,
		open: func(bin string) Scheduler { return NewHTCondorScheduler(bin) },
		used: func() *ResourceSpec { return (&HTCondorScheduler{}).GetJobResources() },
		parse: func(path string, lines []string) (*ScriptSpecs, error) {
			return (&HTCondorScheduler{}).readLines(path, lines)
		},
		parseOnly: ".sub",
	},
}

// directives names the scheduler's directives in a note.
func (k *kind) directives() string { return string(k.name) + " directives" }

// kindOf is the row of a scheduler type, or nil.
func kindOf(t SchedulerType) *kind {
	for _, k := range kinds {
		if k.name == t {
			return k
		}
	}
	return nil
}

// kindOfBin is the scheduler whose submit command bin is, by its file name, or nil.
func kindOfBin(bin string) *kind {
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
