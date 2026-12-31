package scheduler

import (
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/scheduler/jobscript"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// exportsAreOfThisJob reports whether the CNT_ resource variables describe the job this process runs in.
//   - A job that a script inside another job submits by hand inherits the variables of that other job.
func exportsAreOfThisJob() bool {
	job := os.Getenv(jobscript.ExportJobIDVar)
	return job != "" && slices.ContainsFunc(jobenv.Schedulers, func(s jobenv.Scheduler) bool { return os.Getenv(s.Job) == job })
}

// exportedInt64 reads the CNT_ copy of a resource variable, or nil when it is unset or describes another job.
func exportedInt64(name string) *int64 {
	if !exportsAreOfThisJob() {
		return nil
	}
	return jobenv.Int64(jobscript.ExportPrefix + name)
}

// exportedInt is exportedInt64 for a count.
func exportedInt(name string) *int {
	if !exportsAreOfThisJob() {
		return nil
	}
	return jobenv.Int(jobscript.ExportPrefix + name)
}

// CurrentJobResources returns the CPUs, memory and GPUs of the job CondaTainer runs in, or nil outside a job.
//   - The CNT_ variables a CondaTainer job script exports come first, whichever scheduler ran the job, when they are this job's.
//   - Otherwise the variables of the scheduler whose job this is are read.
//   - Ranks is set only from CNT_NRANK. A scheduler's own rank and node counts are not read.
func CurrentJobResources() *model.ResourceSpec {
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
func resourcesFromExports() *model.ResourceSpec {
	cpus := exportedInt("NCPU")
	if cpus == nil {
		return nil
	}
	res := &model.ResourceSpec{CpusPerRank: *cpus}
	if mem := exportedInt64("MEM"); mem != nil {
		res.MemPerRankMB = *mem
	}
	if k := JobKind(); k != nil {
		if job := k.Resources(); job != nil {
			res.Gpu = job.Gpu
		}
	}
	return res
}

// RanksShareMem reports whether a job that asks for rs has ranks that share a node's memory, so the memory of one is known only when the job starts.
func RanksShareMem(rs *model.ResourceSpec) bool {
	s := ActiveScheduler()
	if s == nil || !rs.SharesNodeMem() {
		return false
	}
	k := s.Kind()
	return k.Script.NodeRanks != nil && k.Script.NodeRanks(rs, hostFor(k)) != ""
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
func SizeEnvVars(rs *model.ResourceSpec) []string {
	keep := map[string]bool{"NCPU": true, "MEM": true, "MEM_GB": true}
	var env []string
	for _, kv := range jobscript.ResourceEnvVars(rs) {
		name, _, _ := strings.Cut(kv, "=")
		if keep[strings.TrimPrefix(name, jobscript.ExportPrefix)] {
			env = append(env, kv)
		}
	}
	return env
}

// RunEnvVars returns the resource variables of a script run in place, from the resources rs gives it.
//   - They are SizeEnvVars and OMP_NUM_THREADS.
//   - An OMP_NUM_THREADS that is already set stays, unless forceThreads.
func RunEnvVars(rs *model.ResourceSpec, forceThreads bool) []string {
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
