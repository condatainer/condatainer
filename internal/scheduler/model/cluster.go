package model

import (
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/utils"
)

// GpuInfo holds information about available GPU types in the cluster
type GpuInfo struct {
	Type      string // GPU type/model
	Total     int    // Total number of this GPU type
	Available int    // Currently available
	Partition string // Partition/queue name (optional)
}

// NodeGpu is one GPU type of a node type and how many of it one node carries.
type NodeGpu struct {
	Type    string
	PerNode int
	// Idle is the GPUs of this type that no job holds, over the nodes of the node type that take jobs.
	// Nil when the scheduler does not report it.
	Idle *int
}

// NodeType is a group of nodes of one partition with the same CPUs, GPUs and memory class.
type NodeType struct {
	Nodes int
	// NodesUp is how many of Nodes are allocated or idle, so not down or drained. Nil when the scheduler does not report node state.
	NodesUp *int
	// NodesIdle is how many nodes run no job. CpusIdle is the free CPUs of nodes that take jobs, and
	// CpusTotal is every CPU of the group, down nodes included. Each is nil when the scheduler does not report it.
	NodesIdle *int
	CpusIdle  *int
	CpusTotal *int
	Cpus      int   // CPUs per node
	MemMB     int64 // Memory per node in MB
	// CpusLowerBound and MemLowerBound mark a figure that is the smallest of unequal nodes.
	// The largest node has more.
	CpusLowerBound bool
	MemLowerBound  bool
	Gpus           []NodeGpu // The GPU types every node of the group carries
}

// ResourceLimits holds scheduler resource limits per partition/queue.
// CPU and memory limits are per-node (matching how schedulers report them).
// Where NodeTypes is set, the per-node figures and Nodes are the largest and the sum over it.
type ResourceLimits struct {
	MaxNodes        int           // Maximum nodes per job, 0 when unlimited or not reported
	Nodes           int           // Nodes in the partition, 0 when not reported
	MaxCpusPerNode  int           // Maximum CPUs per node in this partition
	MaxMemMBPerNode int64         // Maximum memory per node in MB
	MaxGpus         int           // Maximum GPUs per job (total across all nodes)
	MaxTime         time.Duration // Longest one job may run, 0 when unlimited or not reported
	TimeUnlimited   bool          // The scheduler says the partition has no time limit
	Partition       string        // Partition/queue name these limits apply to
	State           string        // "up" when the partition runs jobs, else the scheduler's word; "" when not reported
	NodeTypes       []NodeType    // The partition's node groups, empty when the scheduler does not report them
	Default         bool          // The partition a job goes to when none is named
	// CpusLowerBound and MemLowerBound mark a figure that is the smallest of unequal nodes.
	// The largest node has more.
	CpusLowerBound bool
	MemLowerBound  bool
}

// IsUp reports whether the partition runs jobs. A partition whose state is not reported counts as up.
func (l ResourceLimits) IsUp() bool { return l.State == "" || l.State == "up" }

// ClusterInfo holds cluster configuration information
type ClusterInfo struct {
	AvailableGpus   []GpuInfo        // Available GPU types
	Limits          []ResourceLimits // Resource limits per partition
	MaxCpusPerNode  int              // Maximum CPUs available per node (from node info)
	MaxMemMBPerNode int64            // Maximum memory available per node in MB (from node info)
}

// check is the error of a cluster that told nothing: why the first query failed, or ErrClusterInfoUnavailable when none did.
// When some queries told something, the failed ones are only printed with --debug.
func (c *ClusterInfo) Check(failed []error) error {
	if c.MaxCpusPerNode == 0 && c.MaxMemMBPerNode == 0 && len(c.AvailableGpus) == 0 && len(c.Limits) == 0 {
		if len(failed) > 0 {
			return failed[0]
		}
		return ErrClusterInfoUnavailable
	}
	for _, err := range failed {
		utils.PrintDebug("not all of the cluster was read: %v", err)
	}
	return nil
}

// GpuKey names a GPU set, so node types with the same GPUs compare equal.
func GpuKey(gpus []NodeGpu) string {
	parts := make([]string, len(gpus))
	for i, g := range gpus {
		parts[i] = g.Type + ":" + strconv.Itoa(g.PerNode)
	}
	return strings.Join(parts, ",")
}

// AddReported adds two counts a scheduler may not report. The sum is unreported when both are.
func AddReported(a, b *int) *int {
	if a == nil && b == nil {
		return nil
	}
	sum := 0
	if a != nil {
		sum += *a
	}
	if b != nil {
		sum += *b
	}
	return &sum
}
