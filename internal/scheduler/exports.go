package scheduler

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
)

// exportPrefix names the copy of each resource variable that CondaTainer reads back.
// A user's own NCPU or MEM cannot shadow it.
const exportPrefix = "CNT_"

// exportJobIDVar names the variable that records which job the exports describe.
const exportJobIDVar = exportPrefix + "JOB_ID"

// LoginNodeVar names the variable that records the login node a job was submitted from.
const LoginNodeVar = exportPrefix + "LOGIN_NODE"

// LoginNode returns the login node a job is tied to, or "" when none is known.
//   - A recorded value that is a plain host name wins, so a chain of jobs keeps the first login node.
//   - Outside a job it is this node's name.
//   - Inside a job with none recorded it is "", since a compute node is not a login node.
func LoginNode() string {
	if node := os.Getenv(LoginNodeVar); validateNodeName(node) == nil {
		return node
	}
	if IsInsideJob() {
		return ""
	}
	if node, err := os.Hostname(); err == nil && validateNodeName(node) == nil {
		return node
	}
	return ""
}

// writeLoginNodeExport writes the login node as an export line, when one is known.
//   - Every scheduler's job script calls it, with or without a resource spec.
func writeLoginNodeExport(w io.Writer) {
	if node := LoginNode(); node != "" {
		fmt.Fprintf(w, "export %s=%s\n\n", LoginNodeVar, node)
	}
}

// resourceVar is one normalized resource variable.
type resourceVar struct{ name, value string }

// ResourceEnvVars returns the KEY=VALUE resource variables derived from rs.
//   - Scripts read the short names. CurrentJobResources reads the CNT_ copies.
//   - Always set: NNODE, NRANK and NCPU (the CPUs of one rank), each as CNT_<name> too.
//   - OMP_NUM_THREADS is not one of them. Only a run sets it, when it is unset (RunEnvVars).
//   - NRANK_PER_NODE only when RanksPerNode is known.
//   - MEM (MB per rank) and MEM_GB when memory is specified.
//   - Parsing rounds RanksPerNode up when Nodes and Ranks do not divide evenly. The script then enforces the layout memory assumed.
func ResourceEnvVars(rs *ResourceSpec) []string {
	nodes := 1
	cpusPerTask := 1
	var ranksPerNode int // 0 = unknown / free-distribution
	var directNtasks int // rs.Ranks when explicitly set

	if rs != nil {
		if rs.Nodes > 0 {
			nodes = rs.Nodes
		}
		if rs.RanksPerNode > 0 {
			ranksPerNode = rs.RanksPerNode
		}
		if rs.CpusPerRank > 0 {
			cpusPerTask = rs.CpusPerRank
		}
		directNtasks = rs.Ranks
	}

	// Total rank count: prefer the directly set Ranks; fall back to topology derivation.
	ranks := directNtasks
	if ranks <= 0 {
		t := ranksPerNode
		if t <= 0 {
			t = 1
		}
		ranks = nodes * t
	}

	vars := []resourceVar{
		{"NNODE", strconv.Itoa(nodes)},
		{"NRANK", strconv.Itoa(ranks)},
		{"NCPU", strconv.Itoa(cpusPerTask)},
	}
	if ranksPerNode > 0 {
		vars = append(vars, resourceVar{"NRANK_PER_NODE", strconv.Itoa(ranksPerNode)})
	}
	if rs != nil {
		if memPerRankMB := rs.GetMemPerRankMB(); memPerRankMB > 0 {
			vars = append(vars,
				resourceVar{"MEM", strconv.FormatInt(memPerRankMB, 10)},
				resourceVar{"MEM_GB", strconv.FormatInt(memPerRankMB/1024, 10)})
		}
	}

	env := make([]string, 0, 2*len(vars)+1)
	for _, v := range vars {
		env = append(env, v.name+"="+v.value, exportPrefix+v.name+"="+v.value)
	}
	return env
}

// writeResourceExports writes the resource variables of rs as export lines.
//   - Every scheduler's job script calls it, so a job shows the same variables whichever scheduler runs it.
//   - One unset line comes first, so a variable the job inherited from its submitter and rs leaves out does not survive.
//   - jobVar is the scheduler's variable that is set in every job. Its value is recorded beside them.
func writeResourceExports(w io.Writer, rs *ResourceSpec, jobVar string) {
	names := make([]string, 0, 2*len(jobenv.Resources))
	for _, name := range jobenv.Resources {
		names = append(names, name, exportPrefix+name)
	}
	fmt.Fprintf(w, "unset %s\n", strings.Join(names, " "))
	for _, kv := range ResourceEnvVars(rs) {
		fmt.Fprintf(w, "export %s\n", kv)
	}
	fmt.Fprintf(w, "export %s=\"$%s\"\n\n", exportJobIDVar, jobVar)
}

// exportsAreOfThisJob reports whether the CNT_ resource variables describe the job this process runs in.
//   - A job that a script inside another job submits by hand inherits the variables of that other job.
func exportsAreOfThisJob() bool {
	job := os.Getenv(exportJobIDVar)
	return job != "" && slices.ContainsFunc(jobenv.Schedulers, func(s jobenv.Scheduler) bool { return os.Getenv(s.Job) == job })
}

// exportedInt64 reads the CNT_ copy of a resource variable, or nil when it is unset or describes another job.
func exportedInt64(name string) *int64 {
	if !exportsAreOfThisJob() {
		return nil
	}
	return getEnvInt64(exportPrefix + name)
}

// exportedInt is exportedInt64 for a count.
func exportedInt(name string) *int {
	if !exportsAreOfThisJob() {
		return nil
	}
	return getEnvInt(exportPrefix + name)
}

// CurrentJobResources returns the CPUs, memory and GPUs of the job CondaTainer runs in, or nil outside a job.
//   - The CNT_ variables a CondaTainer job script exports come first, whichever scheduler ran the job, when they are this job's.
//   - Otherwise the variables of the scheduler whose job this is are read.
//   - Ranks is set only from CNT_NRANK. A scheduler's own rank and node counts are not read.
func CurrentJobResources() *ResourceSpec {
	if res := resourcesFromExports(); res != nil {
		if ranks := exportedInt("NRANK"); ranks != nil {
			res.Ranks = *ranks
		}
		return res
	}
	if k := JobKind(); k != nil {
		return k.Resources()
	}
	return nil
}

// resourcesFromExports reads the CNT_ variables back into a ResourceSpec.
//   - CNT_NCPU marks them as present.
//   - They are the CPUs and the memory. The GPUs are not exported, so the job's own variables give them.
func resourcesFromExports() *ResourceSpec {
	cpus := exportedInt("NCPU")
	if cpus == nil {
		return nil
	}
	res := &ResourceSpec{CpusPerRank: *cpus}
	if mem := exportedInt64("MEM"); mem != nil {
		res.MemPerNodeMB = *mem
	}
	if k := JobKind(); k != nil {
		if job := k.Resources(); job != nil {
			res.Gpu = job.Gpu
		}
	}
	return res
}

// InMultiRankJob reports whether this process runs in a job whose script exports a CNT_NRANK above one.
//   - A job started without CondaTainer exports none, and counts as one rank.
func InMultiRankJob() bool {
	ranks := exportedInt("NRANK")
	return ranks != nil && *ranks > 1
}

// ompThreadsSet reports whether OMP_NUM_THREADS already has a value.
func ompThreadsSet() bool {
	return os.Getenv("OMP_NUM_THREADS") != ""
}

// SizeEnvVars returns the size of one rank as variables: NCPU, MEM and MEM_GB, each with its CNT_ copy.
//   - The rank variables are not in it. Only the job script header exports them.
func SizeEnvVars(rs *ResourceSpec) []string {
	keep := map[string]bool{"NCPU": true, "MEM": true, "MEM_GB": true}
	var env []string
	for _, kv := range ResourceEnvVars(rs) {
		name, _, _ := strings.Cut(kv, "=")
		if keep[strings.TrimPrefix(name, exportPrefix)] {
			env = append(env, kv)
		}
	}
	return env
}

// RunEnvVars returns the resource variables of a script run in place, from the resources rs gives it.
//   - They are SizeEnvVars and OMP_NUM_THREADS.
//   - An OMP_NUM_THREADS that is already set stays, unless forceThreads.
func RunEnvVars(rs *ResourceSpec, forceThreads bool) []string {
	env := SizeEnvVars(rs)
	if forceThreads || !ompThreadsSet() {
		cpus := 1
		if rs != nil && rs.CpusPerRank > 0 {
			cpus = rs.CpusPerRank
		}
		env = append(env, "OMP_NUM_THREADS="+strconv.Itoa(cpus))
	}
	return env
}

// MultiRankEnvVars returns what a script in a job with more than one rank gets: OMP_NUM_THREADS when it is not set, and nothing else.
//   - The value is the CPUs of one rank, CNT_NCPU.
func MultiRankEnvVars() []string {
	if ompThreadsSet() {
		return nil
	}
	cpus := 1
	if v := exportedInt("NCPU"); v != nil {
		cpus = *v
	}
	return []string{"OMP_NUM_THREADS=" + strconv.Itoa(cpus)}
}
