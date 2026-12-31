package htcondor

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/command"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// htcondorClient is the Client of HTCondor.
// EXPERIMENTAL: HTCondor is not tested on real clusters and may have edge cases. Feedback welcome.
type htcondorClient struct {
	condorSubmitBin    string
	condorQBin         string
	condorStatusBin    string
	condorConfigValBin string
	jobIDRe            *regexp.Regexp
	cachedClusterInfo  *model.ClusterInfo
}

// newHTCondorClient runs HTCondor through its commands, from the absolute path of condor_submit.
func newHTCondorClient(binPath string) *htcondorClient {
	condorQBin := command.Sibling(binPath, "condor_q")
	condorStatusBin := command.Sibling(binPath, "condor_status")
	condorConfigValBin := command.Sibling(binPath, "condor_config_val")

	return &htcondorClient{
		condorSubmitBin:    binPath,
		condorQBin:         condorQBin,
		condorStatusBin:    condorStatusBin,
		condorConfigValBin: condorConfigValBin,
		jobIDRe:            regexp.MustCompile(`submitted to cluster (\d+)`),
	}
}

func (h *htcondorClient) Kind() *model.Kind { return Kind }

func (h *htcondorClient) Bin() string { return h.condorSubmitBin }

// htcondorVersionRe matches the version in "$CondorVersion: 26.0.3 2026-12-16 ... $".
var htcondorVersionRe = regexp.MustCompile(`\$CondorVersion: (\S+)`)

// Version returns the HTCondor version string, or "" on failure.
//   - It asks condor_version, since condor_submit has no option for it.
func (h *htcondorClient) Version(ctx context.Context) string {
	bin := command.Sibling(h.condorSubmitBin, "condor_version")
	if bin == "" {
		return ""
	}
	output, err := command.Run(ctx, "HTCondor", "get-version", bin)
	if err != nil {
		return ""
	}
	if m := htcondorVersionRe.FindSubmatch(output); m != nil {
		return string(m[1])
	}
	return ""
}

var htcondorIDRe = regexp.MustCompile(`^([0-9]+)(\.[0-9]+)?$`)

// parseHTCondorJobID reads the ID of a cluster, "123", or of one process in it, "123.4".
func parseHTCondorJobID(text string) (model.JobID, bool) {
	m := htcondorIDRe.FindStringSubmatch(text)
	switch {
	case m == nil:
		return model.JobID{}, false
	case m[2] != "":
		return model.JobID{Job: m[1], Task: text}, true
	}
	return model.JobID{Job: m[1]}, true
}

// Submit submits an HTCondor job. Any dependency is refused, since its kind lists none.
func (h *htcondorClient) Submit(ctx context.Context, scriptPath string, deps []model.Dependency) (model.JobID, error) {
	if err := Kind.CheckDependencies(deps); err != nil {
		return model.JobID{}, err
	}

	// Execute condor_submit
	output, err := command.Run(ctx, "HTCondor", "submit", h.condorSubmitBin, scriptPath)
	if err != nil {
		return model.JobID{}, model.NewSubmissionError("HTCondor", filepath.Base(scriptPath), string(output), err)
	}

	// Parse job ID (cluster ID) from output
	// Example: "1 job(s) submitted to cluster 12345."
	matches := h.jobIDRe.FindStringSubmatch(string(output))
	if len(matches) < 2 {
		return model.JobID{}, fmt.Errorf("%w: %s", model.ErrJobIDParseFailed, string(output))
	}

	return model.JobID{Job: matches[1]}, nil
}

// ClusterInfo retrieves HTCondor cluster configuration
func (h *htcondorClient) ClusterInfo(ctx context.Context) (*model.ClusterInfo, error) {
	if h.cachedClusterInfo != nil {
		return h.cachedClusterInfo, nil
	}

	info := &model.ClusterInfo{
		AvailableGpus: make([]model.GpuInfo, 0),
		Limits:        make([]model.ResourceLimits, 0),
	}

	if h.condorStatusBin == "" {
		return nil, model.ErrClusterInfoUnavailable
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
	gpus      []model.GpuInfo  // the pool's GPUs, under the default partition
	nodeTypes []model.NodeType // one per machine; the table joins alike ones
}

// htcondorSlots is what the slots of one machine add up to.
type htcondorSlots struct {
	cpus, gpus int
	memMB      int64
}

// getNodeAndGpuInfo queries HTCondor for CPU, memory, and GPU info in a single condor_status call.
func (h *htcondorClient) getNodeAndGpuInfo(ctx context.Context) (htcondorPool, error) {
	output, err := command.Run(ctx, "HTCondor", "query-node-info", h.condorStatusBin,
		"-constraint", "DynamicSlot =!= true", "-af", "TotalSlotCpus", "TotalSlotMemory", "TotalSlotGPUs", "Machine")
	if err != nil {
		return htcondorPool{}, model.NewClusterError("HTCondor", "query node info", command.WithOutput(err, output))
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
		t := model.NodeType{Nodes: 1, Cpus: m.cpus, MemMB: m.memMB}
		if m.gpus > 0 {
			t.Gpus = []model.NodeGpu{{Type: "gpu", PerNode: m.gpus}}
			totalGpus += m.gpus
		}
		pool.nodeTypes = append(pool.nodeTypes, t)
	}
	if totalGpus > 0 {
		pool.gpus = []model.GpuInfo{{Type: "gpu", Total: totalGpus, Partition: htcondorDefaultPartition}}
	}
	return pool
}

// getClusterLimits queries HTCondor for cluster-wide resource limits.
// HTCondor has no partitions or queues, so the pool is one "default" partition of its machines.
func (h *htcondorClient) getClusterLimits(ctx context.Context, pool htcondorPool) []model.ResourceLimits {
	limit := &model.ResourceLimits{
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
		return []model.ResourceLimits{*limit}
	}

	return []model.ResourceLimits{}
}

// getConfigValue queries HTCondor configuration for a specific parameter
func (h *htcondorClient) getConfigValue(ctx context.Context, param string) (string, error) {
	if h.condorConfigValBin == "" {
		return "", fmt.Errorf("condor_config_val not available")
	}

	output, err := command.Run(ctx, "HTCondor", "query-config", h.condorConfigValBin, param)
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(string(output)), nil
}

// States asks condor_q for the status of each job, and why it is held. A failed condor_q is an error.
func (h *htcondorClient) States(ctx context.Context, ids []model.JobID) (map[model.JobID]model.JobState, error) {
	if h.condorQBin == "" {
		return nil, model.NewClusterError("HTCondor", "job status", fmt.Errorf("condor_q not found"))
	}
	return command.StatesEach(ids, func(id string) (model.JobState, error) {
		out, err := command.Run(ctx, "HTCondor", "job-status", h.condorQBin, id, "-af", "JobStatus", "HoldReasonCode")
		if err != nil {
			return model.JobUnknown, model.NewClusterError("HTCondor", "job status", command.WithOutput(err, out))
		}
		return htcondorJobState(string(out)), nil
	})
}

// htcondorHoldExec is the hold reason of a job whose script could not be run. It would fail again if released.
const htcondorHoldExec = "6"

// htcondorJobState reads the lines that condor_q -af JobStatus HoldReasonCode prints, one per proc.
//   - 1 is idle, 2 running, 3 removed, 4 completed, 5 held, 6 transferring output and 7 suspended.
//   - A cluster of several procs has the state of an array.
//   - condor_q prints no line for a job that has left the queue.
func htcondorJobState(out string) model.JobState {
	var procs model.ArrayTasks
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		var state model.JobState
		switch fields[0] {
		case "1":
			state = model.JobPending
		case "5":
			state = model.JobHeld
			if len(fields) > 1 && fields[1] == htcondorHoldExec {
				state = model.JobFailed
			}
		case "2", "6":
			state = model.JobRunning
		case "7":
			state = model.JobSuspended
		case "3":
			state = model.JobCancelled
		case "4":
			state = model.JobSuccess
		default:
			state = model.JobUnknown
		}
		procs.Add(model.JobInfo{State: state})
	}
	if procs.Total() == 0 {
		return model.JobNotFound
	}
	return procs.State()
}

// Cancel runs condor_rm for each job.
func (h *htcondorClient) Cancel(ctx context.Context, ids []model.JobID) ([]model.CancelResult, error) {
	condorRmBin := command.Sibling(h.condorSubmitBin, "condor_rm")
	if condorRmBin == "" {
		return nil, model.NewClusterError("HTCondor", "cancel jobs", fmt.Errorf("condor_rm not found"))
	}
	return command.CancelEach(ctx, "HTCondor", condorRmBin, ids)
}
