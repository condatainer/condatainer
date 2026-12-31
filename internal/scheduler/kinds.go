package scheduler

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/scheduler/htcondor"
	"github.com/condatainer/condatainer/internal/scheduler/lsf"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/scheduler/pbs"
	"github.com/condatainer/condatainer/internal/scheduler/slurm"
)

// kinds are the schedulers, in the order they are looked for on PATH and in a script.
// LSF has a qsub of its own, so its bsub is looked for before PBS.
var kinds = []*model.Kind{slurm.Kind, lsf.Kind, pbs.Kind, htcondor.Kind}

// KindOf is the row of a scheduler type, or nil.
func KindOf(t model.SchedulerType) *model.Kind {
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
func kindNamed(name string) *model.Kind {
	for _, k := range kinds {
		if strings.EqualFold(string(k.Type), name) {
			return k
		}
	}
	return nil
}

// kindOfBin is the scheduler whose submit command bin is, by its file name, or nil.
func kindOfBin(bin string) *model.Kind {
	for _, k := range kinds {
		if k.Submit == filepath.Base(bin) {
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
		names[i] = k.Submit
	}
	last := len(names) - 1
	return fmt.Errorf("%s is not %s or %s", bin, strings.Join(names[:last], ", "), names[last])
}
