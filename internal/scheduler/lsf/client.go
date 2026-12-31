package lsf

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/scheduler/command"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
)

// lsfClient is the Client of IBM Spectrum LSF.
// EXPERIMENTAL: LSF is tested on a small test cluster only and may have edge cases. Feedback welcome.
type lsfClient struct {
	bsubBin           string
	bjobsBin          string
	lshostsBin        string
	bhostsBin         string
	bmgroupBin        string
	bqueuesBin        string
	bparamsBin        string
	jobIDRe           *regexp.Regexp
	cachedClusterInfo *model.ClusterInfo
}

// newLsfClient runs LSF through its commands, from the absolute path of bsub.
func newLsfClient(binPath string) *lsfClient {
	bjobsCmd := command.Sibling(binPath, "bjobs")

	return &lsfClient{
		bsubBin:    binPath,
		bjobsBin:   bjobsCmd,
		lshostsBin: command.Sibling(binPath, "lshosts"),
		bhostsBin:  command.Sibling(binPath, "bhosts"),
		bmgroupBin: command.Sibling(binPath, "bmgroup"),
		bqueuesBin: command.Sibling(binPath, "bqueues"),
		bparamsBin: command.Sibling(binPath, "bparams"),
		jobIDRe:    regexp.MustCompile(`Job <(\d+)> is submitted`),
	}
}

func (l *lsfClient) Kind() *model.Kind { return Kind }

func (l *lsfClient) Bin() string { return l.bsubBin }

// Version returns the LSF version string, or "" on failure.
func (l *lsfClient) Version(ctx context.Context) string {
	version, err := l.getLsfVersion(ctx)
	if err != nil {
		return ""
	}
	return version
}

// getLsfVersion attempts to get the LSF version
func (l *lsfClient) getLsfVersion(ctx context.Context) (string, error) {
	output, err := command.Run(ctx, "LSF", "get-version", l.bsubBin, "-V")
	if err != nil {
		return "", err
	}

	return parseLsfVersion(string(output)), nil
}

var lsfVersionRe = regexp.MustCompile(`LSF\D*(\d+(?:\.\d+)+)`)

// parseLsfVersion reads the version from "IBM Spectrum LSF 10.1.0.0 build 602464, May 13 2025". Else it is the first line.
func parseLsfVersion(out string) string {
	if m := lsfVersionRe.FindStringSubmatch(out); m != nil {
		return m[1]
	}
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	return line
}

// buildLsfDepCondition returns the condition expression for bsub -w, or "" if deps is empty.
// Format: done(ID1) && exit(ID2) && ended(ID3)
// afterok→done(), afternotok→exit(), afterany→ended()
func buildLsfDepCondition(deps []model.Dependency) string {
	var conditions []string
	for _, dep := range deps {
		var lsfFn string
		switch dep.Type {
		case model.DependencyAfterNotOK:
			lsfFn = "exit"
		case model.DependencyAfterAny:
			lsfFn = "ended"
		default: // DependencyAfterOK and any unknown type
			lsfFn = "done"
		}
		for _, id := range dep.JobIDs {
			conditions = append(conditions, fmt.Sprintf("%s(%s)", lsfFn, id))
		}
	}
	return strings.Join(conditions, " && ")
}

// buildLsfArgs returns the bsub arguments derived from deps (not including "< scriptPath").
func buildLsfArgs(deps []model.Dependency) []string {
	var args []string
	if cond := buildLsfDepCondition(deps); cond != "" {
		args = append(args, "-w", cond, "-ti")
	}
	return args
}

var lsfIDRe = regexp.MustCompile(`^([0-9]+)(\[[0-9]+\])?$`)

// parseLsfJobID reads the ID of a job or an array, "123", or of a task, "123[4]".
func parseLsfJobID(text string) (model.JobID, bool) {
	m := lsfIDRe.FindStringSubmatch(text)
	switch {
	case m == nil:
		return model.JobID{}, false
	case m[2] != "":
		return model.JobID{Job: m[1], Task: text}, true
	}
	return model.JobID{Job: m[1]}, true
}

func (l *lsfClient) Submit(ctx context.Context, scriptPath string, deps []model.Dependency) (model.JobID, error) {
	if err := Kind.CheckDependencies(deps); err != nil {
		return model.JobID{}, err
	}
	// LSF reads the script from stdin, so bsub runs under a shell: bsub < script.lsf
	words := append([]string{l.bsubBin}, buildLsfArgs(deps)...)
	shellCmd := utils.ShellWords(words) + " < " + utils.ShellWord(scriptPath)
	output, err := command.Run(ctx, "LSF", "submit", "bash", "-c", shellCmd)
	if err != nil {
		return model.JobID{}, model.NewSubmissionError("LSF", filepath.Base(scriptPath), string(output), err)
	}

	// Parse job ID from output like "Job <12345> is submitted to queue <normal>."
	matches := l.jobIDRe.FindStringSubmatch(string(output))
	if len(matches) < 2 {
		return model.JobID{}, fmt.Errorf("%w: %s", model.ErrJobIDParseFailed, string(output))
	}

	return model.JobID{Job: matches[1]}, nil
}

// parseLsfHostMemoryMB reads an lshosts memory figure such as "31.9G", "65536M" or "262144".
//   - A bare number is KB, the lshosts default. LSF_UNIT_FOR_LIMITS overrides it when set.
//   - "-" means the host did not report it.
func parseLsfHostMemoryMB(memStr string) (int64, error) {
	memStr = strings.ToUpper(strings.TrimSpace(memStr))
	if memStr == "" || memStr == "-" {
		return 0, fmt.Errorf("no memory info")
	}
	digits := strings.TrimRight(memStr, "BKMGTPE")
	value, err := strconv.ParseFloat(digits, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %s", model.ErrInvalidMemoryFormat, memStr)
	}
	unit := strings.TrimSuffix(strings.TrimPrefix(memStr, digits), "B")
	if unit == "" {
		unit = strings.TrimSuffix(strings.ToUpper(lsfConf("LSF_UNIT_FOR_LIMITS")), "B")
	}
	if unit == "" {
		unit = "K"
	}
	factor := map[string]float64{"K": 1.0 / 1024, "M": 1, "G": 1024, "T": 1024 * 1024}[unit]
	if factor == 0 {
		return 0, fmt.Errorf("%w: %s", model.ErrInvalidMemoryFormat, memStr)
	}
	return int64(value * factor), nil
}

// States asks bjobs for the state of each job.
//   - A job LSF has no record of is JobNotFound. bjobs says so in words, and its exit status can be 0.
//   - Any other failure is an error, since it says nothing about the job.
func (l *lsfClient) States(ctx context.Context, ids []model.JobID) (map[model.JobID]model.JobState, error) {
	if l.bjobsBin == "" {
		return nil, model.NewClusterError("LSF", "job status", fmt.Errorf("bjobs not found"))
	}
	return command.StatesEach(ids, func(id string) (model.JobState, error) {
		out, err := command.Run(ctx, "LSF", "job-status", l.bjobsBin, id)
		if strings.Contains(string(out), "Job <"+id+"> is not found") {
			return model.JobNotFound, nil
		}
		if err != nil {
			return model.JobUnknown, model.NewClusterError("LSF", "job status", command.WithOutput(err, out))
		}
		if state := lsfJobState(string(out)); state != model.JobFailed {
			return state, nil
		}
		// Only the reason tells a job that will run again, or a cancelled one, from a failure. A bjobs that cannot print it leaves the failure.
		why, err := command.Run(ctx, "LSF", "job-status", l.bjobsBin, "-noheader", "-o", "jobid user stat exit_reason delimiter=' '", id)
		if state := lsfJobState(string(why)); err == nil && state != model.JobUnknown {
			return state, nil
		}
		return model.JobFailed, nil
	})
}

// lsfJobStates maps the STAT column of bjobs to the job state. A word not listed is JobUnknown.
var lsfJobStates = map[string]model.JobState{
	"PEND": model.JobPending, "WAIT": model.JobPending, "PSUSP": model.JobHeld,
	"RUN": model.JobRunning, "UNKWN": model.JobRunning, "SSUSP": model.JobSuspended, "USUSP": model.JobSuspended,
	"DONE": model.JobSuccess, "EXIT": model.JobFailed, "ZOMBI": model.JobRunning,
}

// lsfExitStates maps the start of an exit reason to the state of an EXIT job that did not fail.
var lsfExitStates = map[string]model.JobState{
	"TERM_REQUEUE_": model.JobPending, "TERM_OWNER": model.JobCancelled,
}

// lsfJobState reads the STAT column of the rows bjobs lists, one for each task of an array, and an exit reason in the column after it.
// A line that does not start with a job number is no row of its own.
func lsfJobState(out string) model.JobState {
	var tasks model.ArrayTasks
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || strings.Trim(fields[0], "0123456789") != "" {
			continue
		}
		state, ok := lsfJobStates[fields[2]]
		if !ok {
			state = model.JobUnknown
		}
		if state == model.JobFailed && len(fields) > 3 {
			for reason, other := range lsfExitStates {
				if strings.HasPrefix(fields[3], reason) {
					state = other
				}
			}
		}
		tasks.Add(model.JobInfo{State: state})
	}
	if tasks.Total() == 0 {
		return model.JobUnknown
	}
	return tasks.State()
}

// Cancel runs bkill for each job.
func (l *lsfClient) Cancel(ctx context.Context, ids []model.JobID) ([]model.CancelResult, error) {
	bkillBin := command.Sibling(l.bsubBin, "bkill")
	if bkillBin == "" {
		return nil, model.NewClusterError("LSF", "cancel jobs", fmt.Errorf("bkill not found"))
	}
	return command.CancelEach(ctx, "LSF", bkillBin, ids)
}
