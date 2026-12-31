package lsf

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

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
	bqueuesBin        string
	jobIDRe           *regexp.Regexp
	cachedClusterInfo *model.ClusterInfo
}

// newLsfClient runs LSF through its commands, from the absolute path of bsub.
func newLsfClient(binPath string) *lsfClient {
	bjobsCmd := command.Sibling(binPath, "bjobs")
	lshostsCmd := command.Sibling(binPath, "lshosts")
	bqueuesCmd := command.Sibling(binPath, "bqueues")

	return &lsfClient{
		bsubBin:    binPath,
		bjobsBin:   bjobsCmd,
		lshostsBin: lshostsCmd,
		bqueuesBin: bqueuesCmd,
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

// ClusterInfo retrieves cluster configuration (GPUs, limits)
func (l *lsfClient) ClusterInfo(ctx context.Context) (*model.ClusterInfo, error) {
	if l.cachedClusterInfo != nil {
		return l.cachedClusterInfo, nil
	}

	info := &model.ClusterInfo{
		AvailableGpus: make([]model.GpuInfo, 0),
		Limits:        make([]model.ResourceLimits, 0),
	}

	var failed []error
	// Two lshosts calls: CPUs and memory per host, then one row per GPU.
	if l.lshostsBin != "" {
		var err error
		if info.MaxCpusPerNode, info.MaxMemMBPerNode, err = l.getHostResources(ctx); err != nil {
			failed = append(failed, err)
		}
		if info.AvailableGpus, err = l.getGpuInfo(ctx); err != nil {
			failed = append(failed, err)
		}
	}
	// Get queue limits; pass already-computed host maxima to avoid re-querying.
	if l.bqueuesBin != "" {
		var err error
		if info.Limits, err = l.getQueueLimits(ctx, info.MaxCpusPerNode, info.MaxMemMBPerNode, info.AvailableGpus); err != nil {
			failed = append(failed, err)
		}
	}

	if err := info.Check(failed); err != nil {
		return nil, err
	}
	if len(failed) == 0 {
		l.cachedClusterInfo = info
	}
	return info, nil
}

// getHostResources queries LSF for the largest host CPU count and memory using lshosts -w.
func (l *lsfClient) getHostResources(ctx context.Context) (int, int64, error) {
	output, err := command.Run(ctx, "LSF", "query-hosts", l.lshostsBin, "-w")
	if err != nil {
		return 0, 0, model.NewClusterError("LSF", "query hosts", command.WithOutput(err, output))
	}
	maxCpus, maxMemMB := parseLshostsResources(string(output))
	return maxCpus, maxMemMB, nil
}

// parseLshostsResources reads lshosts -w rows of
// "HOST_NAME type model cpuf ncpus maxmem maxswp server RESOURCES" and returns the largest
// ncpus and maxmem. A host with "-" for a figure does not count for it.
// https://www.ibm.com/docs/en/SSWRJV_10.1.0/lsf_command_ref/lshosts.1.html
func parseLshostsResources(output string) (int, int64) {
	var maxCpus int
	var maxMemMB int64
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || fields[0] == "HOST_NAME" {
			continue
		}
		if cpus, err := strconv.Atoi(fields[4]); err == nil && cpus > maxCpus {
			maxCpus = cpus
		}
		if memMB, err := parseLsfHostMemoryMB(fields[5]); err == nil && memMB > maxMemMB {
			maxMemMB = memMB
		}
	}
	return maxCpus, maxMemMB
}

// lsfLimitRe is one value of a bqueues -l limit row: a number, its unit, and the host a time is measured on.
var lsfLimitRe = regexp.MustCompile(`([\d.]+)(?:\s+(min|[KMGTPE]))?(?:\s+of\s+\S+)?`)

// parseLsfQueues reads the queues of bqueues -l and the longest run time of each.
//   - A row of names, such as "CPULIMIT RUNLIMIT", is followed by a row with a value for each.
//   - What follows "DEFAULT LIMITS:" is what a job gets when it asks for nothing, so it is not a limit.
//   - MEMLIMIT and TASKLIMIT are for a task and for a job, so they say nothing about a node and are not read.
func parseLsfQueues(output string) map[string]*model.ResourceLimits {
	queues := make(map[string]*model.ResourceLimits)
	var queue *model.ResourceLimits
	var names []string
	defaults := false
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if name, ok := strings.CutPrefix(line, "QUEUE:"); ok {
			queue = &model.ResourceLimits{Partition: strings.TrimSpace(name)}
			queues[queue.Partition] = queue
			names, defaults = nil, false
			continue
		}
		if queue == nil {
			continue
		}
		if at := slices.Index(names, "RUNLIMIT"); at >= 0 && !defaults {
			if values := lsfLimitRe.FindAllStringSubmatch(line, -1); at < len(values) && values[at][2] == "min" {
				if minutes, err := strconv.ParseFloat(values[at][1], 64); err == nil {
					queue.MaxTime = time.Duration(minutes * float64(time.Minute))
				}
			}
		}
		if rest, ok := strings.CutPrefix(line, "DEFAULT LIMITS:"); ok {
			line, defaults = rest, true
		} else if rest, ok := strings.CutPrefix(line, "MAXIMUM LIMITS:"); ok {
			line, defaults = rest, false
		}
		names = strings.Fields(line)
		if slices.ContainsFunc(names, func(name string) bool { return !strings.HasSuffix(name, "LIMIT") }) {
			names = nil
		}
	}
	delete(queues, "")
	return queues
}

// getQueueLimits queries LSF for queue resource limits using bqueues.
// maxCpus/maxMemMB (from getHostResources) are merged in to avoid re-querying hosts.
func (l *lsfClient) getQueueLimits(ctx context.Context, maxCpus int, maxMemMB int64, gpuInfo []model.GpuInfo) ([]model.ResourceLimits, error) {
	output, err := command.Run(ctx, "LSF", "query-queues", l.bqueuesBin, "-l")
	if err != nil {
		return nil, model.NewClusterError("LSF", "query queues", command.WithOutput(err, output))
	}

	queueLimits := parseLsfQueues(string(output))

	// Merge host-level maxima into each queue that has no config-set value.
	if maxCpus > 0 || maxMemMB > 0 {
		for queueName, limit := range queueLimits {
			if limit.MaxCpusPerNode == 0 && maxCpus > 0 {
				limit.MaxCpusPerNode = maxCpus
			}
			if limit.MaxMemMBPerNode == 0 && maxMemMB > 0 {
				limit.MaxMemMBPerNode = maxMemMB
			}
			queueLimits[queueName] = limit
		}
	}

	// Convert map to slice
	limits := make([]model.ResourceLimits, 0, len(queueLimits))

	// Calculate GPU count per queue from GPU info
	gpusByQueue := make(map[string]int)
	for _, gpu := range gpuInfo {
		queue := gpu.Partition
		if queue == "" {
			// If no queue assigned, add to all queues
			for qName := range queueLimits {
				gpusByQueue[qName] += gpu.Total
			}
		} else {
			gpusByQueue[queue] += gpu.Total
		}
	}

	for queueName, limit := range queueLimits {
		// Assign GPU count for this queue
		if maxGpus, ok := gpusByQueue[queueName]; ok {
			limit.MaxGpus = maxGpus
		}
		limits = append(limits, *limit)
	}

	// Sort by queue name for consistent output
	sort.Slice(limits, func(i, j int) bool {
		return limits[i].Partition < limits[j].Partition
	})

	return limits, nil
}

// getGpuInfo queries LSF for the GPUs of every host using lshosts -gpu. Without -w it cuts long model names.
func (l *lsfClient) getGpuInfo(ctx context.Context) ([]model.GpuInfo, error) {
	output, err := command.Run(ctx, "LSF", "query-gpu-info", l.lshostsBin, "-gpu", "-w")
	if err != nil {
		return nil, model.NewClusterError("LSF", "query GPU info", command.WithOutput(err, output))
	}
	return parseLshostsGpu(string(output)), nil
}

// parseLshostsGpu reads lshosts -gpu rows of "HOST_NAME gpu_id gpu_model gpu_driver ...".
//   - There is one row per GPU, so a model's total is its row count. Models keep the order of their first row.
//   - Only the first row of a host names it. The others start with a space.
//   - The queue is not known, so the partition stays empty.
func parseLshostsGpu(output string) []model.GpuInfo {
	var gpus []model.GpuInfo
	idx := make(map[string]int)
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && !strings.HasPrefix(line, " ") {
			fields = fields[1:]
		}
		if len(fields) < 2 {
			continue
		}
		if _, err := strconv.Atoi(fields[0]); err != nil {
			continue
		}
		gpu := fields[1]
		i, ok := idx[gpu]
		if !ok {
			gpus = append(gpus, model.GpuInfo{Type: gpu})
			i = len(gpus) - 1
			idx[gpu] = i
		}
		gpus[i].Total++
		gpus[i].Available++ // LSF does not report how many are in use here
	}
	return gpus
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
