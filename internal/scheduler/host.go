package scheduler

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/scheduler/jobscript"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
)

// host is the scheduler of this machine: its type and the absolute path of its submit command.
type host struct {
	kind *model.Kind
	bin  string
}

// findHost finds the scheduler of this machine: the one the settings name, else the first submit command on PATH.
//   - ErrSchedulerBin is a scheduler.bin that cannot be run here. PATH is not searched then.
//   - ErrSchedulerType is a scheduler.bin that is not the command of scheduler.type.
//   - ErrSchedulerUnsupported is a submit command that is another scheduler's.
func findHost() (*host, error) {
	bin, k := keyBin.Get(), kindNamed(keyType.Get())
	switch {
	case bin != "":
		return hostOf(bin, k)
	case k == nil:
		return searchPathOnce()
	}
	if _, err := exec.LookPath(k.Submit); err != nil {
		return nil, fmt.Errorf("%w: %s is not on PATH", model.ErrSchedulerNotFound, k.Submit)
	}
	return hostOf(k.Submit, k)
}

// hostOf is the scheduler of a submit command. A plain name is looked up on PATH.
// A command of the scheduler that scheduler.type names, set, is taken without a check. With a nil set it must not be another scheduler's.
func hostOf(bin string, set *model.Kind) (*host, error) {
	k := kindOfBin(bin)
	path, err := exec.LookPath(bin)
	switch {
	case k != nil && set != nil && k != set:
		return nil, fmt.Errorf("%w: %s is not %s", model.ErrSchedulerType, bin, set.Submit)
	case k == nil || err != nil:
		return nil, fmt.Errorf("%w: %s", model.ErrSchedulerBin, bin)
	}
	if path, err = filepath.Abs(path); err != nil {
		return nil, fmt.Errorf("%w: %w", model.ErrSchedulerBin, err)
	}
	if k.Refuse != nil && set == nil {
		if err := k.Refuse(path); err != nil {
			return nil, err
		}
	}
	return &host{kind: k, bin: path}, nil
}

// found is the scheduler last found on PATH, and the PATH it was found on.
var found struct {
	sync.Mutex
	path string
	host *host
}

// searchPathOnce is searchPath, repeated until a scheduler is found and when PATH changes.
func searchPathOnce() (*host, error) {
	found.Lock()
	defer found.Unlock()
	path := os.Getenv("PATH")
	if found.host != nil && found.path == path {
		return found.host, nil
	}
	h, err := searchPath()
	found.path, found.host = path, h
	return h, err
}

// searchPath looks for each scheduler's submit command on PATH.
// One that is refused is passed over, and its reason is returned when no other is found.
func searchPath() (*host, error) {
	err := model.ErrSchedulerNotFound
	for _, k := range kinds {
		if _, lookErr := exec.LookPath(k.Submit); lookErr != nil {
			continue
		}
		h, hostErr := hostOf(k.Submit, nil)
		if hostErr == nil {
			return h, nil
		}
		err = hostErr
	}
	return nil, err
}

// Find opens the scheduler of this machine, whether or not jobs are submitted to it.
func Find() (model.Client, error) {
	h, err := findHost()
	if err != nil {
		return nil, err
	}
	return h.kind.Open(h.bin), nil
}

// hostFor is this machine as a reader or a writer of k's directives sees it.
func hostFor(k *model.Kind) model.Host {
	if h, err := findHost(); err == nil && h.kind == k {
		return model.Host{Bin: h.bin}
	}
	return model.Host{}
}

// Configured reports whether scheduler.bin names the scheduler, so it was not searched for on PATH.
func Configured() bool { return keyBin.Get() != "" }

// Features are the things CondaTainer does with a scheduler beyond submitting to it, in the words of the commands.
//   - missing are the ones it does not do with this one.
//   - "mpi" is a job of several ranks.
func Features(s model.Client) (supported, missing []string) {
	add := func(ok bool, names ...string) {
		if ok {
			supported = append(supported, names...)
		} else {
			missing = append(missing, names...)
		}
	}
	_, lists := s.(model.JobLister)
	add(true, "partitions")
	add(lists, "jobs", "cancel")
	add(len(s.Kind().Dependencies) > 0, "dependencies")
	add(s.Kind().MultiRank, "mpi")
	return supported, missing
}

// CanSubmit is nil when jobs are submitted, else the reason they are not: ErrSubmitOff or the error of Find.
// Being inside a job is not a reason, since a command may submit from there.
func CanSubmit() error {
	if !keySubmitJob.Get() {
		return model.ErrSubmitOff
	}
	_, err := findHost()
	return err
}

// Enabled reports whether jobs are submitted.
func Enabled() bool { return CanSubmit() == nil }

// HostType is the type of this machine's scheduler, which a script is translated for.
//   - The active scheduler, else the one scheduler.type or scheduler.bin names, also when its command is not here, else the one on PATH.
func HostType() model.SchedulerType {
	if s := ActiveScheduler(); s != nil {
		return s.Kind().Type
	}
	if k := kindNamed(keyType.Get()); k != nil {
		return k.Type
	}
	if k := kindOfBin(keyBin.Get()); k != nil {
		return k.Type
	}
	if h, err := searchPathOnce(); err == nil {
		return h.kind.Type
	}
	return model.SchedulerUnknown
}

// JobScheduler returns the scheduler to ask about a job of a type, or nil when this host has none of that type.
//   - An empty type is any scheduler.
//   - With submission off none is active, and asking about a job submits nothing.
func JobScheduler(jobType string) model.Client {
	is := func(s model.Client) bool { return jobType == "" || strings.EqualFold(string(s.Kind().Type), jobType) }
	if s := ActiveScheduler(); s != nil && is(s) {
		return s
	}
	if s, err := Find(); err == nil && is(s) {
		return s
	}
	return nil
}

// Init finds the scheduler of this machine and makes it the active one.
func Init() (model.SchedulerType, error) {
	s, err := Find()
	if err != nil {
		ClearActiveScheduler()
		return model.SchedulerUnknown, err
	}
	SetActiveScheduler(s)
	return s.Kind().Type, nil
}

var warnedUnusable sync.Once

// WarnUnusable warns once that work which asks for a job runs here, because the scheduler cannot be used.
//   - Submission turned off and no scheduler at all are normal, and so is a missing host path inside a job.
func WarnUnusable() {
	err := CanSubmit()
	unusable := errors.Is(err, model.ErrSchedulerBin) || errors.Is(err, model.ErrSchedulerType) || errors.Is(err, model.ErrSchedulerUnsupported)
	if jobenv.IsInsideJob() || !unusable {
		return
	}
	warnedUnusable.Do(func() { utils.PrintWarning("No job is submitted: %v", err) })
}

// WriteJobScript writes the script of a job for the scheduler k into dir, and returns the path to submit.
//   - It sets the job's Stdout and Stderr to the paths the job logs to, /dev/null for an array.
//   - Nothing is written when the job is refused.
func WriteJobScript(k *model.Kind, job *model.JobSpec, dir string) (string, error) {
	return jobscript.Write(k, hostFor(k), job, dir)
}

// WriteNewJobScript is WriteJobScript under a name no other job has: job.Name with the time added, which job.Name becomes.
func WriteNewJobScript(k *model.Kind, job *model.JobSpec, dir string) (string, error) {
	return jobscript.WriteNew(k, hostFor(k), job, dir, time.Now())
}

// ShellSettings reads the job settings that the submit command of k takes from the shell, for a job that asks for script.
// They are empty for no scheduler, and for one whose variables are not read.
func ShellSettings(k *model.Kind, script *model.ScriptSpecs) (model.ShellSettings, error) {
	if k == nil || k.ShellSettings == nil {
		return model.ShellSettings{}, nil
	}
	return k.ShellSettings(script)
}
