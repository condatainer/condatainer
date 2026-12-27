package scheduler

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// pbsClient is the Client of PBS.
//
// NOTE: Only PBS Pro/OpenPBS is supported; Torque is not in the plan.
//
// EXPERIMENTAL: PBS is not tested on real clusters and may have edge cases. Feedback welcome.
type pbsClient struct {
	qsubBin           string
	qstatBin          string
	pbsnodesBin       string
	cachedClusterInfo *ClusterInfo
}

// newPbsClient runs PBS through its commands, from the absolute path of qsub.
func newPbsClient(binPath string) *pbsClient {
	qstatCmd := siblingBin(binPath, "qstat")
	pbsnodesCmd := siblingBin(binPath, "pbsnodes")

	return &pbsClient{
		qsubBin:     binPath,
		qstatBin:    qstatCmd,
		pbsnodesBin: pbsnodesCmd,
	}
}

func (p *pbsClient) Kind() *Kind { return KindOf(SchedulerPBS) }

func (p *pbsClient) Bin() string { return p.qsubBin }

// Version returns the PBS version string, or "" on failure.
func (p *pbsClient) Version(ctx context.Context) string {
	version, err := p.getPbsVersion(ctx)
	if err != nil {
		return ""
	}
	return version
}

// getPbsVersion attempts to get the PBS version
func (p *pbsClient) getPbsVersion(ctx context.Context) (string, error) {
	output, err := runCommand(ctx, "PBS", "get-version", p.qsubBin, "--version")
	if err != nil {
		return "", err
	}

	versionStr := strings.TrimSpace(string(output))
	return versionStr, nil
}

// buildPbsDepFlag returns the -W depend= flag string for qsub, or "" if deps is empty.
// Format: -W depend=afterok:ID1:ID2,afternotok:ID3,afterany:ID4
func buildPbsDepFlag(deps []Dependency) string {
	var parts []string
	for _, dep := range deps {
		if len(dep.JobIDs) > 0 {
			parts = append(parts, dep.Type+":"+strings.Join(dep.JobIDs, ":"))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf("-W depend=%s", strings.Join(parts, ","))
}

// pbsJobIDRe matches the line of qsub's output that is the job ID, such as "123.server" or "123[].server".
// A site can print notes on lines around it.
var pbsJobIDRe = regexp.MustCompile(`(?m)^[0-9]+(\[\])?(\.\S+)?[ \t\r]*$`)

// openDependencies returns the dependencies that still have to be waited for.
//   - qsub accepts a job that waits for an ended one, and PBS may then hold it for ever or delete it without a word.
//   - A dependency that an ended job already meets is left out, and one it can never meet is an error.
//   - So is a job PBS has no record of, since how it ended is not known.
//   - A job whose state cannot be read is kept, and qsub answers for it.
func (p *pbsClient) openDependencies(ctx context.Context, deps []Dependency) ([]Dependency, error) {
	var open []Dependency
	for _, dep := range deps {
		var waiting []string
		for _, id := range dep.JobIDs {
			state, err := StateOf(ctx, p, id)
			switch {
			case err != nil || !state.Gone():
				waiting = append(waiting, id)
			case state == JobNotFound:
				return nil, fmt.Errorf("%w: PBS has no record of job %s, which may have ended; nothing was submitted", ErrDependencyEnded, id)
			case dep.Type == DependencyAfterOK && state != JobSuccess, dep.Type == DependencyAfterNotOK && state == JobSuccess:
				return nil, fmt.Errorf("%w: job %s has already ended (%s), so %s cannot be met; nothing was submitted", ErrDependencyEnded, id, state, dep.Type)
			}
		}
		if len(waiting) > 0 {
			open = append(open, Dependency{Type: dep.Type, JobIDs: waiting})
		}
	}
	return open, nil
}

// pbsLimitedArray matches an array directive of tasks 1 to N with a limit, the form of --array-limit.
var pbsLimitedArray = regexp.MustCompile(`(?m)^#PBS (-J 1-(?:[2-9]|[1-9][0-9]+)%[1-9][0-9]*)$`)

// limitedPbsArray returns the array option of a job script that has a limit, or "".
func limitedPbsArray(scriptPath string) string {
	data, err := os.ReadFile(scriptPath)
	if err != nil {
		return ""
	}
	if m := pbsLimitedArray.FindSubmatch(data); m != nil {
		return string(m[1])
	}
	return ""
}

// Submit submits a job with qsub and returns its ID.
func (p *pbsClient) Submit(ctx context.Context, scriptPath string, deps []Dependency) (string, error) {
	if err := CheckDependencies(SchedulerPBS, deps); err != nil {
		return "", err
	}
	deps, err := p.openDependencies(ctx, deps)
	if err != nil {
		return "", err
	}
	args := []string{scriptPath}

	// Add dependency flag if provided
	if flag := buildPbsDepFlag(deps); flag != "" {
		args = append([]string{flag}, args...)
	}

	// Execute qsub
	output, err := runCommand(ctx, "PBS", "submit", p.qsubBin, args...)
	if err != nil {
		// The range is valid without its %limit, so the limit is what this PBS refuses.
		if strings.Contains(string(output), "illegal -J value") {
			if limited := limitedPbsArray(scriptPath); limited != "" {
				return "", fmt.Errorf("%w: qsub refused %q", ErrArrayLimitUnsupported, limited)
			}
		}
		return "", NewSubmissionError("PBS", filepath.Base(scriptPath), string(output), err)
	}

	jobID := strings.TrimSpace(pbsJobIDRe.FindString(string(output)))
	if jobID == "" {
		return "", fmt.Errorf("%w: %s", ErrJobIDParseFailed, string(output))
	}

	return jobID, nil
}

// ClusterInfo retrieves cluster configuration (GPUs, limits)
// Returns nil if information is not available
func (p *pbsClient) ClusterInfo(ctx context.Context) (*ClusterInfo, error) {
	if p.cachedClusterInfo != nil {
		return p.cachedClusterInfo, nil
	}

	info := &ClusterInfo{
		AvailableGpus: make([]GpuInfo, 0),
		Limits:        make([]ResourceLimits, 0),
	}

	var failed []error
	var nodeInfo map[string]ResourceLimits
	if p.pbsnodesBin != "" {
		var err error
		if nodeInfo, info.AvailableGpus, err = p.getNodeInfoByQueue(ctx); err != nil {
			failed = append(failed, err)
		}
		for _, r := range nodeInfo {
			info.MaxCpusPerNode = max(info.MaxCpusPerNode, r.MaxCpusPerNode)
			info.MaxMemMBPerNode = max(info.MaxMemMBPerNode, r.MaxMemMBPerNode)
		}
	}
	if p.qstatBin != "" {
		limits, err := p.getQueueLimits(ctx)
		if err != nil {
			failed = append(failed, err)
		} else {
			info.AvailableGpus = joinPbsNodes(limits, nodeInfo, info.AvailableGpus)
			info.Limits = limits
		}
	}

	if err := info.check(failed); err != nil {
		return nil, err
	}
	if len(failed) == 0 {
		p.cachedClusterInfo = info
	}
	return info, nil
}

// joinPbsNodes gives each queue the size and the GPUs of its nodes, and returns the GPUs with the queue each is in.
//   - A node that names a queue serves that queue alone, and the queue has no other nodes.
//   - The nodes that name none, under "" in nodes and gpus, serve every other queue.
func joinPbsNodes(queues []ResourceLimits, nodes map[string]ResourceLimits, gpus []GpuInfo) []GpuInfo {
	own := map[string]bool{}
	for queue := range nodes {
		own[queue] = true
	}
	for _, gpu := range gpus {
		own[gpu.Partition] = true
	}
	joined := make([]GpuInfo, 0, len(gpus))
	for i := range queues {
		queue := &queues[i]
		from := queue.Partition
		if !own[from] {
			from = ""
		}
		if node := nodes[from]; node.MaxCpusPerNode > 0 {
			queue.MaxCpusPerNode = node.MaxCpusPerNode
		}
		if node := nodes[from]; node.MaxMemMBPerNode > 0 {
			queue.MaxMemMBPerNode = node.MaxMemMBPerNode
		}
		for _, gpu := range gpus {
			if gpu.Partition == from {
				gpu.Partition = queue.Partition
				queue.MaxGpus += gpu.Total
				joined = append(joined, gpu)
			}
		}
	}
	return joined
}

// getNodeInfoByQueue queries PBS for node CPU/mem and GPU info in a single pbsnodes -a call.
// Returns per-queue max CPU/mem and a GPU list. The nodes that name no queue are under "".
func (p *pbsClient) getNodeInfoByQueue(ctx context.Context) (map[string]ResourceLimits, []GpuInfo, error) {
	output, err := runCommand(ctx, "PBS", "query-node-info", p.pbsnodesBin, "-a")
	if err != nil {
		return nil, nil, NewClusterError("PBS", "query node info", withOutput(err, output))
	}

	nodeInfo := make(map[string]ResourceLimits)
	gpuMap := make(map[string]*GpuInfo)

	lines := strings.Split(string(output), "\n")
	var currentNode string
	var nodeCpus int
	var nodeMemKB int64
	var nodeState string
	var nodeQueue string
	var nodeGpus int

	flushNode := func() {
		if currentNode == "" {
			return
		}
		active := nodeState == "free" || nodeState == "job-exclusive" || strings.Contains(nodeState, "busy")

		// Per-queue max CPU/mem (active nodes only)
		if active {
			nodeMB := nodeMemKB / 1024
			if existing, ok := nodeInfo[nodeQueue]; ok {
				if nodeCpus > existing.MaxCpusPerNode {
					existing.MaxCpusPerNode = nodeCpus
				}
				if nodeMB > existing.MaxMemMBPerNode {
					existing.MaxMemMBPerNode = nodeMB
				}
				nodeInfo[nodeQueue] = existing
			} else {
				nodeInfo[nodeQueue] = ResourceLimits{
					Partition:       nodeQueue,
					MaxCpusPerNode:  nodeCpus,
					MaxMemMBPerNode: nodeMB,
				}
			}
		}

		// GPU info: PBS names no GPU model, and a request carries a count alone, so every GPU is of type gpu.
		if nodeGpus > 0 {
			if existing, ok := gpuMap[nodeQueue]; ok {
				existing.Total += nodeGpus
			} else {
				gpuMap[nodeQueue] = &GpuInfo{
					Type:      "gpu",
					Total:     nodeGpus,
					Partition: nodeQueue,
				}
			}
		}
	}

	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		if !strings.Contains(line, "=") {
			flushNode()
			currentNode = line
			nodeCpus, nodeMemKB, nodeGpus = 0, 0, 0
			nodeState, nodeQueue = "", ""
			continue
		}

		if currentNode == "" {
			continue
		}

		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		value := strings.TrimSpace(parts[1])

		switch key {
		case "state":
			nodeState = value
		case "queue":
			nodeQueue = value
		case "np", "pcpus":
			fmt.Sscanf(value, "%d", &nodeCpus)
		case "resources_available.ncpus":
			fmt.Sscanf(value, "%d", &nodeCpus)
		case "resources_available.mem":
			nodeMemKB, _ = parsePbsMemory(value)
		case "resources_available.ngpus":
			fmt.Sscanf(value, "%d", &nodeGpus)
		}
	}
	flushNode()

	gpus := make([]GpuInfo, 0, len(gpuMap))
	for _, g := range gpuMap {
		gpus = append(gpus, *g)
	}
	return nodeInfo, gpus, nil
}

// getQueueLimits queries PBS for queue resource limits using qstat -Qf.
func (p *pbsClient) getQueueLimits(ctx context.Context) ([]ResourceLimits, error) {
	output, err := runCommand(ctx, "PBS", "query-queues", p.qstatBin, "-Qf")
	if err != nil {
		return nil, NewClusterError("PBS", "query queues", withOutput(err, output))
	}

	queueLimits := make(map[string]*ResourceLimits)
	var currentQueue string

	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		// Queue name line starts with "Queue: "
		if strings.HasPrefix(line, "Queue: ") {
			currentQueue = strings.TrimSpace(strings.TrimPrefix(line, "Queue:"))
			if currentQueue != "" {
				queueLimits[currentQueue] = &ResourceLimits{
					Partition: currentQueue,
				}
			}
			continue
		}

		// Skip if no current queue
		if currentQueue == "" {
			continue
		}

		// Parse key = value pairs (indented lines)
		line = strings.TrimSpace(line)
		if !strings.Contains(line, "=") {
			continue
		}

		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}

		key := strings.TrimSpace(parts[0])
		value := strings.TrimSpace(parts[1])
		limit := queueLimits[currentQueue]

		switch key {
		case "resources_max.walltime", "max_walltime":
			if duration, err := parsePbsWalltime(value); err == nil && duration > 0 {
				limit.MaxTime = duration
			}
		case "resources_max.mem", "max_mem":
			if memKB, err := parsePbsMemory(value); err == nil && memKB > 0 {
				memMB := memKB / 1024
				limit.MaxMemMBPerNode = memMB
			}
		case "resources_max.ncpus", "max_ncpus":
			var cpus int
			if _, err := fmt.Sscanf(value, "%d", &cpus); err == nil && cpus > 0 {
				limit.MaxCpusPerNode = cpus
			}
		case "resources_available.nodect", "total_nodes":
			var nodes int
			if _, err := fmt.Sscanf(value, "%d", &nodes); err == nil && nodes > 0 {
				limit.MaxNodes = nodes
			}
		case "enabled":
			// Skip disabled queues
			if value == "False" {
				delete(queueLimits, currentQueue)
				currentQueue = ""
			}
		}
	}

	limits := make([]ResourceLimits, 0, len(queueLimits))
	for _, limit := range queueLimits {
		limits = append(limits, *limit)
	}

	// Sort by queue name for consistent output
	sort.Slice(limits, func(i, j int) bool {
		return limits[i].Partition < limits[j].Partition
	})

	return limits, nil
}

// The low byte of a PBS server error is the exit status of qstat.
const (
	pbsExitUnknownJob  = 153 // PBSE_UNKJOBID: the server has no record of the job
	pbsExitFinishedJob = 35  // PBSE_HISTJOBID: the job has ended, and only qstat -x shows it
)

// States asks qstat for the state of each job.
//   - A job the server does not know is JobNotFound.
//   - An ended job is read from the job history.
//   - Any other failure is an error, since it says nothing about the job.
func (p *pbsClient) States(ctx context.Context, ids []string) (map[string]JobState, error) {
	if p.qstatBin == "" {
		return nil, NewClusterError("PBS", "job status", fmt.Errorf("qstat not found"))
	}
	return statesEach(ids, func(id string) (JobState, error) {
		out, err := runCommand(ctx, "PBS", "job-status", p.qstatBin, "-f", id)
		if pbsSaid(err, out, pbsExitFinishedJob, "Job has finished") {
			out, err = runCommand(ctx, "PBS", "job-history", p.qstatBin, "-x", "-f", id)
		}
		if pbsSaid(err, out, pbsExitUnknownJob, "Unknown Job Id") {
			return JobNotFound, nil
		}
		if err != nil {
			return JobUnknown, NewClusterError("PBS", "job status", withOutput(err, out))
		}
		return pbsJobState(string(out)), nil
	})
}

// pbsSaid reports whether a PBS command failed with this exit status and these words.
func pbsSaid(err error, out []byte, status int, words string) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == status && strings.Contains(string(out), words)
}

// pbsJobState reads job_state from qstat -f. A finished job succeeded when its Exit_status is 0.
//   - B is an array with a task that has started, and S a suspended job.
func pbsJobState(out string) JobState {
	fields := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), " = "); ok {
			fields[key] = value
		}
	}
	switch fields["job_state"] {
	case "Q", "H", "W", "T":
		return JobPending
	case "R", "E", "B", "S":
		return JobRunning
	case "C", "F":
		if fields["Exit_status"] == "0" {
			return JobSuccess
		}
		return JobFailed
	}
	return JobUnknown
}

// Cancel runs qdel for each job.
func (p *pbsClient) Cancel(ctx context.Context, ids []string) ([]CancelResult, error) {
	qdelBin := siblingBin(p.qsubBin, "qdel")
	if qdelBin == "" {
		return nil, NewClusterError("PBS", "cancel jobs", fmt.Errorf("qdel not found"))
	}
	return cancelEach(ctx, "PBS", qdelBin, ids)
}
