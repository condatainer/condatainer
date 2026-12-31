package model

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/jobrequest"
)

// GpuSpec holds GPU requirements parsed from scheduler directives.
type GpuSpec struct {
	Type  string   // GPU type/model (e.g., "h100", "a100", "v100")
	Count int      // Number of GPUs, for what Per says
	Per   GpuShare // what Count is for
	Raw   string   // Raw GPU specification string from scheduler
}

// GpuShare is what a number of GPUs is for.
// GpusPerNode gives the number for each node, where there is one.
type GpuShare int

const (
	GpuPerNode GpuShare = iota
	GpuPerRank
	GpuPerJob // only with several ranks
)

// ResourceSpec holds compute geometry for a job.
// A nil pointer means resource parsing failed.
type ResourceSpec struct {
	Nodes        int           // Number of nodes
	Ranks        int           // MPI ranks of the job (0 = not set; use Nodes*RanksPerNode)
	RanksPerNode int           // MPI ranks per node (0 = non-uniform distribution, e.g. multi-chunk PBS)
	CpusPerRank  int           // CPUs of one rank
	MemPerRankMB int64         // RAM of one rank in MB (#MEM, -m)
	MemPerCpuMB  int64         // RAM per logical CPU in MB (SLURM --mem-per-cpu, LSF rusage[mem]÷CpusPerRank)
	MemPerNodeMB int64         // Total RAM per node in MB (SLURM --mem, PBS mem=)
	Gpu          *GpuSpec      // GPU requirements (nil = no GPU)
	Time         time.Duration // Job walltime limit
	Exclusive    bool          // Request exclusive node access (no other jobs on the same node)
	Given        Layout        // Which part of the layout the script itself gives
	// SelectExtra is the PBS select resources outside the spec, as written and joined by ":",
	// such as "gpu_id=gpu0". Every chunk of the select carries them. Only PBS writes it.
	SelectExtra string
}

// Layout says which numbers a script gives. A parser works out the others from them.
type Layout struct {
	Nodes        bool
	RanksPerNode bool
}

// Reasons SetLayout refuses a number of ranks or nodes.
var (
	ErrRanksPerNode   = errors.New("the script sets ranks per node; give both --nrank and --nnode")
	ErrRanksFromNodes = errors.New("the ranks of the script follow from its nodes; give both --nrank and --nnode")
	ErrTooManyNodes   = errors.New("more nodes than ranks")
)

// SetLayout replaces the number of ranks, of nodes, or both, and spreads the ranks evenly. 0 keeps what the script gives.
//   - One number alone is refused when the script gives ranks per node, since the script then says nothing about which of the others stays.
//   - Ranks with no node count, here or in the script, are placed by the scheduler.
func (rs *ResourceSpec) SetLayout(ranks, nodes int) error {
	if ranks == 0 && nodes == 0 {
		return nil
	}
	if ranks == 0 || nodes == 0 {
		if rs.Given.RanksPerNode {
			return ErrRanksPerNode
		}
		if ranks == 0 && rs.Ranks == 0 && rs.Nodes > 1 {
			return ErrRanksFromNodes
		}
	}
	if ranks == 0 {
		ranks = rs.GetRanks()
	}
	if nodes == 0 && rs.Given.Nodes {
		nodes = rs.Nodes
	}
	rs.Spread(ranks, nodes)
	return rs.CheckNodes()
}

// CheckNodes refuses more nodes than ranks.
func (rs *ResourceSpec) CheckNodes() error {
	if ranks := rs.GetRanks(); rs.Nodes > ranks {
		return fmt.Errorf("%w (%d and %d)", ErrTooManyNodes, rs.Nodes, ranks)
	}
	return nil
}

// Spread sets the layout to ranks over nodes, evenly. nodes is 0 when the scheduler chooses them.
func (rs *ResourceSpec) Spread(ranks, nodes int) {
	if ranks == 1 {
		nodes = max(nodes, 1)
	}
	rs.Ranks, rs.Nodes, rs.RanksPerNode = ranks, nodes, 0
	if nodes > 0 {
		rs.RanksPerNode = (ranks + nodes - 1) / nodes
	}
}

// GpusPerNode returns the GPUs of each node. ok is false when the nodes get different numbers, or are not known before the job starts.
func (rs *ResourceSpec) GpusPerNode() (n int, ok bool) {
	switch {
	case rs.Gpu == nil:
		return 0, true
	case rs.Gpu.Per == GpuPerNode || !rs.IsMPI():
		return rs.Gpu.Count, true
	case rs.Nodes <= 0:
		return 0, false
	case rs.Gpu.Per == GpuPerJob:
		return rs.Gpu.Count / rs.Nodes, rs.Gpu.Count%rs.Nodes == 0
	}
	perNode := rs.RanksPerNode
	if perNode <= 0 {
		perNode = (rs.GetRanks() + rs.Nodes - 1) / rs.Nodes
	}
	return rs.Gpu.Count * perNode, perNode*rs.Nodes == rs.GetRanks()
}

// IsMPI returns true if the job requests more than one MPI rank.
func (rs *ResourceSpec) IsMPI() bool {
	if rs == nil {
		return false
	}
	return rs.GetRanks() > 1
}

// IsOpenMP returns true if the job requests more than one CPU per rank.
func (rs *ResourceSpec) IsOpenMP() bool {
	if rs == nil {
		return false
	}
	return rs.CpusPerRank > 1
}

// GetRanks returns the effective number of ranks.
// Prefers Ranks if set; otherwise returns Nodes * RanksPerNode (minimum 1).
func (rs *ResourceSpec) GetRanks() int {
	if rs.Ranks > 0 {
		return rs.Ranks
	}
	n := rs.Nodes
	if n <= 0 {
		n = 1
	}
	t := rs.RanksPerNode
	if t <= 0 {
		t = 1
	}
	return n * t
}

// SharesNodeMem reports whether the ranks of a node share its memory in a number that is known only when the job starts.
//   - It is so for several ranks with no node count and a memory for each node.
func (rs *ResourceSpec) SharesNodeMem() bool {
	return rs.IsMPI() && rs.Nodes <= 0 && rs.RanksPerNode <= 0 && rs.MemPerRankMB <= 0 && rs.MemPerCpuMB <= 0 && rs.MemPerNodeMB > 0
}

// GetMemPerNodeMB returns the memory of each node in MB, or 0 when it is not given or the ranks of a node are not known.
func (rs *ResourceSpec) GetMemPerNodeMB() int64 {
	ranks := int64(rs.RanksPerNode)
	if !rs.IsMPI() {
		ranks = 1
	}
	switch {
	case rs.MemPerRankMB > 0:
		return rs.MemPerRankMB * ranks
	case rs.MemPerCpuMB > 0 && rs.RanksPerNode > 0:
		return rs.MemPerCpuMB * int64(max(rs.CpusPerRank, 1)*rs.RanksPerNode)
	}
	return rs.MemPerNodeMB
}

// GetMemPerRankMB returns the memory of one rank in MB, or 0 when none is given.
//   - Memory given per node is divided over the ranks of a node, or whole when they are not known.
func (rs *ResourceSpec) GetMemPerRankMB() int64 {
	switch {
	case rs.MemPerRankMB > 0:
		return rs.MemPerRankMB
	case rs.MemPerCpuMB > 0:
		return rs.MemPerCpuMB * int64(max(rs.CpusPerRank, 1))
	}
	return rs.MemPerNodeMB / int64(max(rs.RanksPerNode, 1))
}

// CpuShareMB returns the memory to ask for with each CPU, or 0 when the memory is asked for each node.
//   - Memory per rank is asked for with each CPU when there are several ranks, so a rank has it on whichever node it runs. It rounds up.
func (rs *ResourceSpec) CpuShareMB() int64 {
	if rs.MemPerRankMB > 0 && rs.IsMPI() {
		cpus := int64(max(rs.CpusPerRank, 1))
		return (rs.MemPerRankMB + cpus - 1) / cpus
	}
	return rs.MemPerCpuMB
}

// RuntimeConfig holds job-level control settings (name, I/O paths, notifications).
type RuntimeConfig struct {
	JobName      string // Identifier for the job
	WorkDir      string // Working directory for the job (e.g. initialdir in HTCondor, --chdir in SLURM)
	Stdout       string // Standard output file path
	Stderr       string // Standard error file path
	EmailOnBegin bool   // Notification on job start
	EmailOnEnd   bool   // Notification on job end
	EmailOnFail  bool   // Notification on job failure/abort
	MailUser     string // Target email/user for notifications (empty = submitting user)
	Partition    string // Partition/queue to submit to (cleared on cross-scheduler translation)
	Account      string // Billing/allocation account to submit under (cleared on cross-scheduler translation)
	// ExcludeNodes is the nodes the job must not run on (cleared on cross-scheduler translation).
	// Nil means unset, so scheduler.exclude_nodes applies. A non-nil empty list clears it.
	ExcludeNodes []string
}

// ExcludedNodes returns the nodes the job is kept off: the job's own list when set, else
// scheduler.exclude_nodes.
func (rc *RuntimeConfig) ExcludedNodes() []string {
	if rc.ExcludeNodes != nil {
		return rc.ExcludeNodes
	}
	return ExcludeNodes()
}

// ScriptSpecs holds the full result of parsing a scheduler script.
type ScriptSpecs struct {
	ScriptPath    string        // Absolute path of the parsed script (for HTCondor .sub: the executable)
	Spec          *ResourceSpec // Compute geometry (nil = resource parse failed)
	SpecErr       error         // Why the resource parse failed (nil when Spec is set)
	Control       RuntimeConfig // Job control settings
	HasDirectives bool          // True if any scheduler directive (#SBATCH, #PBS, etc.) was found
	// NativeResources is true when a native directive set a resource, or the resource directives did not parse.
	// A script whose directives set none takes its resources from the #KEY: headers.
	NativeResources bool
	// Conditions says which line each header with conditional lines chose.
	Conditions     []jobrequest.Condition
	RawFlags       []string      // ALL original directives — immutable audit log
	RemainingFlags []string      // Directives not absorbed by Spec or Control
	ScriptType     SchedulerType // Scheduler type detected from script directives
	// ProxyVia, when non-empty, causes writeJobHeader to emit
	// "condatainer proxy start --via <host>" at the top of the job body.
	// Set by callers when scheduler.proxy_per_job names their job kind.
	ProxyVia string
}

// ResolvePath returns path resolved against WorkDir when the path is relative.
//   - If WorkDir is empty, falls back to the process CWD via filepath.Abs.
//   - Already-absolute or empty paths are returned unchanged.
func (rc *RuntimeConfig) ResolvePath(path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	if rc.WorkDir != "" {
		return filepath.Join(rc.WorkDir, path)
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

// AbsStdout returns the absolute path for the Stdout file, resolved against WorkDir.
func (rc *RuntimeConfig) AbsStdout() string { return rc.ResolvePath(rc.Stdout) }

// AbsStderr returns the absolute path for the Stderr file, resolved against WorkDir.
func (rc *RuntimeConfig) AbsStderr() string { return rc.ResolvePath(rc.Stderr) }

// HasSchedulerSpecs returns true if ScriptSpecs contains meaningful scheduler directives.
// This is used to determine if a script should be submitted to a scheduler,
// rather than relying on RawFlags which may be cleared during cross-scheduler translation.
func HasSchedulerSpecs(specs *ScriptSpecs) bool {
	if specs == nil {
		return false
	}
	// Check if any scheduler directive was found during parsing
	return specs.HasDirectives
}

// IsUnparsed reports having directives but no valid resource spec.
func IsUnparsed(specs *ScriptSpecs) bool {
	return specs != nil && specs.HasDirectives && specs.Spec == nil
}

// GetSpecDefaults returns the resources of one rank for what a script does not set.
//   - They are the scheduler.ncpu, scheduler.mem and scheduler.time settings.
//   - Every scheduler's parser starts from them, and so does a script with no resources.
func GetSpecDefaults() ResourceSpec {
	rs := DefaultSpec()
	rs.Ranks = 1
	return rs
}

// Override updates rs in-place with non-zero/non-nil fields from other.
//   - Fields in other that are zero/nil are skipped (rs retains its value).
//   - Memory is one value, per rank, per CPU or per node. Whichever other sets replaces the one rs had.
//   - Safe to call with a nil other.
func (rs *ResourceSpec) Override(other *ResourceSpec) {
	if other == nil {
		return
	}
	if other.Nodes > 0 {
		rs.Nodes = other.Nodes
	}
	if other.Ranks > 0 {
		rs.Ranks = other.Ranks
	}
	if other.RanksPerNode > 0 {
		rs.RanksPerNode = other.RanksPerNode
	}
	if other.CpusPerRank > 0 {
		rs.CpusPerRank = other.CpusPerRank
	}
	if other.MemPerRankMB > 0 || other.MemPerCpuMB > 0 || other.MemPerNodeMB > 0 {
		rs.MemPerRankMB, rs.MemPerCpuMB, rs.MemPerNodeMB = other.MemPerRankMB, other.MemPerCpuMB, other.MemPerNodeMB
	}
	if other.Gpu != nil {
		rs.Gpu = other.Gpu
	}
	if other.Time > 0 {
		rs.Time = other.Time
	}
	if other.Exclusive {
		rs.Exclusive = other.Exclusive
	}
	if other.SelectExtra != "" {
		rs.SelectExtra = other.SelectExtra
	}
}

// ResolveResourceSpecFrom merges resources in priority order. The result is never nil.
//   - defaults, then scriptSpecs.Spec when HasDirectives is true, then the non-zero fields of jobResources.
//   - It tests HasDirectives, not Spec != nil. A script without directives gets Spec filled with scheduler defaults, which would replace the caller's.
func ResolveResourceSpecFrom(defaults ResourceSpec, jobResources *ResourceSpec, scriptSpecs *ScriptSpecs) *ResourceSpec {
	base := defaults
	if scriptSpecs != nil && scriptSpecs.HasDirectives && scriptSpecs.Spec != nil {
		base = *scriptSpecs.Spec
	}
	base.Override(jobResources)
	return &base
}

// ResolveResourceSpec merges resources using the priority chain:
//
//	GetSpecDefaults() → scriptSpecs.Spec (when HasDirectives=true) → jobResources
//
// Always returns a non-nil *ResourceSpec.
func ResolveResourceSpec(jobResources *ResourceSpec, scriptSpecs *ScriptSpecs) *ResourceSpec {
	return ResolveResourceSpecFrom(GetSpecDefaults(), jobResources, scriptSpecs)
}
