package scheduler

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/condatainer/condatainer/internal/utils"
)

// host is the scheduler of this machine: its type and the absolute path of its submit command.
type host struct {
	kind *kind
	bin  string
}

// findHost finds the scheduler of this machine: the one scheduler.bin names, else the first submit command on PATH.
//   - ErrSchedulerBin is a scheduler.bin that cannot be run here. PATH is not searched then.
//   - ErrSchedulerUnsupported is a submit command that is another scheduler's.
func findHost() (*host, error) {
	if bin := keyBin.Get(); bin != "" {
		return hostOf(bin)
	}
	return searchPathOnce()
}

// hostOf is the scheduler of a configured submit command. A plain name is looked up on PATH.
func hostOf(bin string) (*host, error) {
	k := kindOfBin(bin)
	path, err := exec.LookPath(bin)
	if k == nil || err != nil {
		return nil, fmt.Errorf("%w: %s", ErrSchedulerBin, bin)
	}
	if k.refuse != nil {
		if err := k.refuse(); err != nil {
			return nil, err
		}
	}
	if path, err = filepath.Abs(path); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSchedulerBin, err)
	}
	return &host{kind: k, bin: path}, nil
}

// found is the scheduler last found on PATH, and the environment it was found in.
var found struct {
	sync.Mutex
	key  string
	host *host
}

// searchPathOnce is searchPath, repeated until a scheduler is found and when the environment it reads changes.
func searchPathOnce() (*host, error) {
	found.Lock()
	defer found.Unlock()
	key := os.Getenv("PATH") + "\n" + os.Getenv("SGE_ROOT")
	if found.host != nil && found.key == key {
		return found.host, nil
	}
	h, err := searchPath()
	found.key, found.host = key, h
	return h, err
}

// searchPath looks for each scheduler's submit command on PATH.
// One that is refused is passed over, and its reason is returned when no other is found.
func searchPath() (*host, error) {
	err := ErrSchedulerNotFound
	for _, k := range kinds {
		if _, lookErr := exec.LookPath(k.submit); lookErr != nil {
			continue
		}
		h, hostErr := hostOf(k.submit)
		if hostErr == nil {
			return h, nil
		}
		err = hostErr
	}
	return nil, err
}

// Find opens the scheduler of this machine, whether or not jobs are submitted to it.
func Find() (Scheduler, error) {
	h, err := findHost()
	if err != nil {
		return nil, err
	}
	return h.kind.open(h.bin), nil
}

// Configured reports whether scheduler.bin names the scheduler, so it was not searched for on PATH.
func Configured() bool { return keyBin.Get() != "" }

// Features are the things CondaTainer does with a scheduler beyond submitting to it, in the words of the commands.
func Features(s Scheduler) []string {
	features := []string{"partitions"}
	if _, ok := s.(JobLister); ok {
		features = append(features, "jobs", "cancel")
	}
	if k := kindOf(s.GetType()); k != nil && len(k.dependencies) > 0 {
		features = append(features, "dependencies")
	}
	return features
}

// CanSubmit is nil when jobs are submitted, else the reason they are not: ErrSubmitOff or the error of Find.
// Being inside a job is not a reason, since a command may submit from there.
func CanSubmit() error {
	if !keySubmitJob.Get() {
		return ErrSubmitOff
	}
	_, err := findHost()
	return err
}

// Enabled reports whether jobs are submitted.
func Enabled() bool { return CanSubmit() == nil }

// HostType is the type of this machine's scheduler, which a script is translated for.
//   - The active scheduler, else the one scheduler.bin names, also when the file is not here, else the one on PATH.
func HostType() SchedulerType {
	if s := ActiveScheduler(); s != nil {
		return s.GetType()
	}
	if k := kindOfBin(keyBin.Get()); k != nil {
		return k.name
	}
	if h, err := searchPathOnce(); err == nil {
		return h.kind.name
	}
	return SchedulerUnknown
}

// JobScheduler returns the scheduler to ask about a job of a type, or nil when this host has none of that type.
//   - An empty type is any scheduler.
//   - With submission off none is active, and asking about a job submits nothing.
func JobScheduler(jobType string) Scheduler {
	is := func(s Scheduler) bool { return jobType == "" || strings.EqualFold(string(s.GetType()), jobType) }
	if s := ActiveScheduler(); s != nil && is(s) {
		return s
	}
	if s, err := Find(); err == nil && is(s) {
		return s
	}
	return nil
}

// Init finds the scheduler of this machine and makes it the active one.
func Init() (SchedulerType, error) {
	s, err := Find()
	if err != nil {
		ClearActiveScheduler()
		return SchedulerUnknown, err
	}
	SetActiveScheduler(s)
	return s.GetType(), nil
}

var warnedUnusable sync.Once

// WarnUnusable warns once that work which asks for a job runs here, because the scheduler cannot be used.
//   - Submission turned off and no scheduler at all are normal, and so is a missing host path inside a job.
func WarnUnusable() {
	err := CanSubmit()
	if IsInsideJob() || !errors.Is(err, ErrSchedulerBin) && !errors.Is(err, ErrSchedulerUnsupported) {
		return
	}
	warnedUnusable.Do(func() { utils.PrintWarning("No job is submitted: %v", err) })
}
