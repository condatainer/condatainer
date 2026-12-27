package scheduler

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// htcondorClient is the Client of HTCondor.
// EXPERIMENTAL: HTCondor is not tested on real clusters and may have edge cases. Feedback welcome.
type htcondorClient struct {
	condorSubmitBin    string
	condorQBin         string
	condorStatusBin    string
	condorConfigValBin string
	jobIDRe            *regexp.Regexp
	cachedClusterInfo  *ClusterInfo
}

// newHTCondorClient runs HTCondor through its commands, from the absolute path of condor_submit.
func newHTCondorClient(binPath string) *htcondorClient {
	condorQBin := siblingBin(binPath, "condor_q")
	condorStatusBin := siblingBin(binPath, "condor_status")
	condorConfigValBin := siblingBin(binPath, "condor_config_val")

	return &htcondorClient{
		condorSubmitBin:    binPath,
		condorQBin:         condorQBin,
		condorStatusBin:    condorStatusBin,
		condorConfigValBin: condorConfigValBin,
		jobIDRe:            regexp.MustCompile(`submitted to cluster (\d+)`),
	}
}

func (h *htcondorClient) Kind() *Kind { return KindOf(SchedulerHTCondor) }

func (h *htcondorClient) Bin() string { return h.condorSubmitBin }

// htcondorVersionRe matches the version in "$CondorVersion: 26.0.3 2026-12-16 ... $".
var htcondorVersionRe = regexp.MustCompile(`\$CondorVersion: (\S+)`)

// Version returns the HTCondor version string, or "" on failure.
//   - It asks condor_version, since condor_submit has no option for it.
func (h *htcondorClient) Version(ctx context.Context) string {
	bin := siblingBin(h.condorSubmitBin, "condor_version")
	if bin == "" {
		return ""
	}
	output, err := runCommand(ctx, "HTCondor", "get-version", bin)
	if err != nil {
		return ""
	}
	if m := htcondorVersionRe.FindSubmatch(output); m != nil {
		return string(m[1])
	}
	return ""
}

// Submit submits an HTCondor job. Any dependency is refused, since its kind lists none.
func (h *htcondorClient) Submit(ctx context.Context, scriptPath string, deps []Dependency) (string, error) {
	if err := CheckDependencies(SchedulerHTCondor, deps); err != nil {
		return "", err
	}

	// Execute condor_submit
	output, err := runCommand(ctx, "HTCondor", "submit", h.condorSubmitBin, scriptPath)
	if err != nil {
		return "", NewSubmissionError("HTCondor", filepath.Base(scriptPath), string(output), err)
	}

	// Parse job ID (cluster ID) from output
	// Example: "1 job(s) submitted to cluster 12345."
	matches := h.jobIDRe.FindStringSubmatch(string(output))
	if len(matches) < 2 {
		return "", fmt.Errorf("%w: %s", ErrJobIDParseFailed, string(output))
	}

	jobID := matches[1]
	return jobID, nil
}

// ClusterInfo retrieves HTCondor cluster configuration
func (h *htcondorClient) ClusterInfo(ctx context.Context) (*ClusterInfo, error) {
	if h.cachedClusterInfo != nil {
		return h.cachedClusterInfo, nil
	}

	info := &ClusterInfo{
		AvailableGpus: make([]GpuInfo, 0),
		Limits:        make([]ResourceLimits, 0),
	}

	if h.condorStatusBin == "" {
		return nil, ErrClusterInfoUnavailable
	}

	// Single condor_status call: CPU, mem, and GPU info per machine.
	pool, err := h.getNodeAndGpuInfo(ctx)
	if err != nil {
		return nil, err
	}
	info.MaxCpusPerNode = pool.maxCpus
	info.MaxMemMBPerNode = pool.maxMemMB
	info.AvailableGpus = pool.gpus
	info.Limits = h.getClusterLimits(ctx, pool)

	h.cachedClusterInfo = info
	return info, nil
}

// htcondorDefaultPartition is the one partition an HTCondor pool is shown as.
const htcondorDefaultPartition = "default"

// htcondorPool is the machines of a pool as condor_status reports them.
type htcondorPool struct {
	maxCpus   int
	maxMemMB  int64
	machines  int
	gpus      []GpuInfo  // the pool's GPUs, under the default partition
	nodeTypes []NodeType // one per machine; the table joins alike ones
}

// htcondorSlots is what the slots of one machine add up to.
type htcondorSlots struct {
	cpus, gpus int
	memMB      int64
}

// getNodeAndGpuInfo queries HTCondor for CPU, memory, and GPU info in a single condor_status call.
func (h *htcondorClient) getNodeAndGpuInfo(ctx context.Context) (htcondorPool, error) {
	output, err := runCommand(ctx, "HTCondor", "query-node-info", h.condorStatusBin,
		"-constraint", "DynamicSlot =!= true", "-af", "TotalSlotCpus", "TotalSlotMemory", "TotalSlotGPUs", "Machine")
	if err != nil {
		return htcondorPool{}, NewClusterError("HTCondor", "query node info", withOutput(err, output))
	}
	return parseHTCondorPool(string(output)), nil
}

// parseHTCondorPool reads condor_status -af TotalSlotCpus TotalSlotMemory TotalSlotGPUs Machine, one line per slot.
//   - A machine has one partitionable slot, or several fixed ones that add up. The dynamic slots are parts of a partitionable one and are not listed.
//   - A slot with no GPUs prints undefined or 0 for TotalSlotGPUs.
//   - HTCondor names no GPU type, so every GPU is of type gpu.
func parseHTCondorPool(output string) htcondorPool {
	var pool htcondorPool
	slots := map[string]*htcondorSlots{}
	var machines []string
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		var cpus, gpuCount int
		var memMB int64
		fmt.Sscanf(fields[0], "%d", &cpus)
		fmt.Sscanf(fields[1], "%d", &memMB)
		fmt.Sscanf(fields[2], "%d", &gpuCount)

		name := strings.Join(fields[3:], " ")
		if slots[name] == nil {
			slots[name] = &htcondorSlots{}
			machines = append(machines, name)
		}
		m := slots[name]
		m.cpus, m.memMB, m.gpus = m.cpus+cpus, m.memMB+memMB, m.gpus+gpuCount
	}

	pool.machines = len(machines)
	totalGpus := 0
	for _, name := range machines {
		m := slots[name]
		pool.maxCpus = max(pool.maxCpus, m.cpus)
		pool.maxMemMB = max(pool.maxMemMB, m.memMB)
		t := NodeType{Nodes: 1, Cpus: m.cpus, MemMB: m.memMB}
		if m.gpus > 0 {
			t.Gpus = []NodeGpu{{Type: "gpu", PerNode: m.gpus}}
			totalGpus += m.gpus
		}
		pool.nodeTypes = append(pool.nodeTypes, t)
	}
	if totalGpus > 0 {
		pool.gpus = []GpuInfo{{Type: "gpu", Total: totalGpus, Partition: htcondorDefaultPartition}}
	}
	return pool
}

// getClusterLimits queries HTCondor for cluster-wide resource limits.
// HTCondor has no partitions or queues, so the pool is one "default" partition of its machines.
func (h *htcondorClient) getClusterLimits(ctx context.Context, pool htcondorPool) []ResourceLimits {
	limit := &ResourceLimits{
		Partition:       htcondorDefaultPartition,
		Nodes:           pool.machines,
		MaxCpusPerNode:  pool.maxCpus,
		MaxMemMBPerNode: pool.maxMemMB,
		NodeTypes:       pool.nodeTypes,
	}

	// Try to get max walltime from config if condor_config_val is available
	if h.condorConfigValBin != "" {
		if maxTime, err := h.getConfigValue(ctx, "MAX_JOB_RUNTIME"); err == nil && maxTime != "" {
			// MAX_JOB_RUNTIME is in seconds
			if seconds, err := strconv.ParseInt(maxTime, 10, 64); err == nil && seconds > 0 {
				limit.MaxTime = time.Duration(seconds) * time.Second
			}
		}
	}

	for _, gpu := range pool.gpus {
		limit.MaxGpus += gpu.Total
	}

	// If we have any limits set, return them
	if limit.MaxCpusPerNode > 0 || limit.MaxMemMBPerNode > 0 || limit.MaxTime > 0 || limit.MaxGpus > 0 {
		return []ResourceLimits{*limit}
	}

	return []ResourceLimits{}
}

// getConfigValue queries HTCondor configuration for a specific parameter
func (h *htcondorClient) getConfigValue(ctx context.Context, param string) (string, error) {
	if h.condorConfigValBin == "" {
		return "", fmt.Errorf("condor_config_val not available")
	}

	output, err := runCommand(ctx, "HTCondor", "query-config", h.condorConfigValBin, param)
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(string(output)), nil
}

// States asks condor_q for the JobStatus attribute of each job. A failed condor_q is an error.
func (h *htcondorClient) States(ctx context.Context, ids []string) (map[string]JobState, error) {
	if h.condorQBin == "" {
		return nil, NewClusterError("HTCondor", "job status", fmt.Errorf("condor_q not found"))
	}
	return statesEach(ids, func(id string) (JobState, error) {
		out, err := runCommand(ctx, "HTCondor", "job-status", h.condorQBin, id, "-af", "JobStatus")
		if err != nil {
			return JobUnknown, NewClusterError("HTCondor", "job status", withOutput(err, out))
		}
		return htcondorJobState(string(out)), nil
	})
}

// htcondorJobState reads the JobStatus lines that condor_q -af JobStatus prints, one per proc.
//   - 1 (idle) and 5 (held) are pending, 2 (running), 6 (transferring output) and 7 (suspended) running, 3 (removed) cancelled, 4 (completed) success.
//   - A cluster of several procs is running while one runs, else pending while one waits.
//   - condor_q prints no line for a job that has left the queue.
func htcondorJobState(out string) JobState {
	var procs ArrayTasks
	for _, line := range strings.Split(out, "\n") {
		var state JobState
		switch strings.TrimSpace(line) {
		case "":
			continue
		case "1", "5":
			state = JobPending
		case "2", "6", "7":
			state = JobRunning
		case "3":
			state = JobCancelled
		case "4":
			state = JobSuccess
		default:
			state = JobUnknown
		}
		procs.add(JobInfo{State: state})
	}
	if procs.Total() == 0 {
		return JobNotFound
	}
	return procs.state()
}

// Cancel runs condor_rm for each job.
func (h *htcondorClient) Cancel(ctx context.Context, ids []string) ([]CancelResult, error) {
	condorRmBin := siblingBin(h.condorSubmitBin, "condor_rm")
	if condorRmBin == "" {
		return nil, NewClusterError("HTCondor", "cancel jobs", fmt.Errorf("condor_rm not found"))
	}
	return cancelEach(ctx, "HTCondor", condorRmBin, ids)
}
