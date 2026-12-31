package slurm

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/scheduler/directive"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// slurmBlacklistedFlags lists SLURM directives that change the CPUs, tasks or nodes a job gets in a
// way the resource spec cannot hold: CPU topology, task distribution, a CPU floor, oversubscription,
// a node file and heterogeneous jobs. Any match leaves the resource directives unparsed.
var slurmBlacklistedFlags = []string{
	"--gpus-per-socket",
	"--sockets-per-node",
	"--cores-per-socket",
	"--threads-per-core",
	"--ntasks-per-socket",
	"--ntasks-per-core",
	"--distribution", "-m",
	"--extra-node-info", "-B",
	"--hint",
	"--mincpus",
	"--overcommit", "-O",
	"--nodefile", "-F",
	"hetjob",
}

// parseSlurm reads the directives of a script.
func parseSlurm(scriptPath string, lines []string, _ model.Host) (*model.ScriptSpecs, error) {
	lines = directive.HeaderLines(scriptPath, lines, slurmDirectiveLines)
	return directive.Parse(scriptPath, lines, slurmDirectiveLines, parseSlurmControl, parseSlurmResources)
}

var slurmDirectiveRe = regexp.MustCompile(`^\s*#SBATCH\s+(.+)$`)

// slurmAttached is a short sbatch option that takes a value, with the value joined to it.
var slurmAttached = regexp.MustCompile(`^-[aAbBcCdDeFGiJLmMnNopqStwx][^\s=]`)

// slurmDirectiveLines returns the options of the #SBATCH lines, one each.
func slurmDirectiveLines(lines []string) []string {
	var out []string
	for _, line := range lines {
		if m := slurmDirectiveRe.FindStringSubmatch(line); m != nil {
			out = append(out, directive.Split(directive.StripComment(m[1]), slurmAttached)...)
		}
	}
	return out
}

// parseSlurmControl consumes job control directives (name, I/O, email) from the directive list.
// Returns the populated RuntimeConfig, unconsumed directives, and any critical error.
func parseSlurmControl(directives []string) (model.RuntimeConfig, []string, error) {
	var rc model.RuntimeConfig
	var unconsumed []string

	for _, flag := range directives {
		consumed := true
		switch {
		case directive.Matches(flag, "--job-name", "-J"):
			rc.JobName, _ = directive.Value(flag, "--job-name", "-J")
		case directive.Matches(flag, "--chdir", "-D"):
			v, _ := directive.Value(flag, "--chdir", "-D")
			rc.WorkDir = directive.AbsPath(directive.Unquote(v))
		case directive.Matches(flag, "--output", "-o"):
			v, _ := directive.Value(flag, "--output", "-o")
			rc.Stdout = directive.Unquote(v)
		case directive.Matches(flag, "--error", "-e"):
			v, _ := directive.Value(flag, "--error", "-e")
			rc.Stderr = directive.Unquote(v)
		case directive.Matches(flag, "--partition", "-p"):
			rc.Partition, _ = directive.Value(flag, "--partition", "-p")
		case directive.Matches(flag, "--account", "-A"):
			rc.Account, _ = directive.Value(flag, "--account", "-A")
		case directive.Matches(flag, "--exclude", "-x"):
			v, _ := directive.Value(flag, "--exclude", "-x")
			rc.ExcludeNodes = splitSlurmNodeList(v)
		case directive.Matches(flag, "--mail-user"):
			rc.MailUser, _ = directive.Value(flag, "--mail-user")
		case directive.Matches(flag, "--mail-type"):
			rawMailType, _ := directive.Value(flag, "--mail-type")
			mailType := strings.ToUpper(rawMailType)
			if mailType == "NONE" {
				rc.EmailOnBegin = false
				rc.EmailOnEnd = false
				rc.EmailOnFail = false
			} else {
				// A word with no field here, such as TIME_LIMIT_80, keeps the whole line for the job.
				for _, t := range strings.Split(mailType, ",") {
					switch strings.TrimSpace(t) {
					case "ALL":
						rc.EmailOnBegin = true
						rc.EmailOnEnd = true
						rc.EmailOnFail = true
					case "BEGIN":
						rc.EmailOnBegin = true
					case "END":
						rc.EmailOnEnd = true
					case "FAIL", "REQUEUE", "INVALID_DEPEND":
						rc.EmailOnFail = true
					default:
						consumed = false
					}
				}
			}
		default:
			consumed = false
		}
		if !consumed {
			unconsumed = append(unconsumed, flag)
		}
	}
	return rc, unconsumed, nil
}

// slurmGpuGres reports whether a --gres value asks for a GPU.
func slurmGpuGres(value string) bool {
	return slices.ContainsFunc(strings.Split(value, ","), func(e string) bool { return e == "gpu" || strings.HasPrefix(e, "gpu:") })
}

// parseSlurmResources consumes the compute resource directives and returns the ResourceSpec with the unused directives.
//   - It returns nil on a blacklisted flag or an unresolvable interdependency.
//   - A memory of zero, which is all of the node's, and no time limit have no field in the spec. They pass through as written.
//   - Phase 1 scans every directive into temporaries.
//   - Phase 2 resolves in dependency order: Nodes and Tasks, GPU, CPU, memory, time.
func parseSlurmResources(directives []string) (*model.ResourceSpec, []string, error) {
	defaults := model.GetSpecDefaults()

	// ── Phase 1: Scan ────────────────────────────────────────────────────────
	var (
		nodes            int = defaults.Nodes
		ntasksPerNode    int
		totalNtasks      int
		hasNtasksPerNode bool
		hasTotalNtasks   bool

		cpusPerTask    int = defaults.CpusPerRank
		hasCpusPerTask bool
		cpusPerGpu     int
		hasCpusPerGpu  bool

		// GPU: at most one form expected; last one seen wins in Phase 1.
		// Resolution priority in Phase 2: gres > per-node > total > per-task.
		gpuGresStr      string // --gres=gpu:... (per-node by SLURM definition)
		gpuPerNodeStr   string // --gpus-per-node=...
		gpuTotalStr     string // --gpus=... (total across all nodes)
		gpuPerTaskStr   string // --gpus-per-task=...
		ntasksPerGpu    int
		hasNtasksPerGpu bool

		memStr       string // --mem
		memPerCpuStr string // --mem-per-cpu (resolved after CPU)
		memPerGpuStr string // --mem-per-gpu (resolved after GPU)
		timeStr      string

		exclusive bool

		nodelist    string
		hasNodelist bool
	)

	var unconsumed []string

	for _, flag := range directives {
		// Blacklist: topology flags we cannot translate → unparsed immediately.
		for _, bl := range slurmBlacklistedFlags {
			if flag == bl || directive.Matches(flag, bl) {
				return nil, directives, fmt.Errorf("%s is not supported", flag)
			}
		}

		consumed := true
		var parseErr error

		switch {
		case directive.Matches(flag, "--nodes", "-N"):
			_, parseErr = directive.ScanInt(flag, &nodes, "--nodes", "-N")
		case directive.Matches(flag, "--ntasks-per-node", "--tasks-per-node"):
			_, parseErr = directive.ScanInt(flag, &ntasksPerNode, "--ntasks-per-node", "--tasks-per-node")
			hasNtasksPerNode = true
		case directive.Matches(flag, "--ntasks", "-n"):
			_, parseErr = directive.ScanInt(flag, &totalNtasks, "--ntasks", "-n")
			hasTotalNtasks = true
		case directive.Matches(flag, "--cpus-per-task", "-c"):
			_, parseErr = directive.ScanInt(flag, &cpusPerTask, "--cpus-per-task", "-c")
			hasCpusPerTask = true
		case directive.Matches(flag, "--cpus-per-gpu"):
			_, parseErr = directive.ScanInt(flag, &cpusPerGpu, "--cpus-per-gpu")
			hasCpusPerGpu = true
		case directive.Matches(flag, "--gres"):
			v, _ := directive.Value(flag, "--gres")
			entries := strings.Split(v, ",")
			switch {
			case !slurmGpuGres(v):
				consumed = false
			case len(entries) > 1:
				return nil, directives, errors.New("--gres mixes a GPU with other resources")
			default:
				gpuGresStr = v
			}
		case directive.Matches(flag, "--gpus", "-G"):
			gpuTotalStr, _ = directive.Value(flag, "--gpus", "-G")
		case directive.Matches(flag, "--gpus-per-node"):
			gpuPerNodeStr, _ = directive.Value(flag, "--gpus-per-node")
		case directive.Matches(flag, "--gpus-per-task"):
			gpuPerTaskStr, _ = directive.Value(flag, "--gpus-per-task")
		case directive.Matches(flag, "--ntasks-per-gpu"):
			_, parseErr = directive.ScanInt(flag, &ntasksPerGpu, "--ntasks-per-gpu")
			hasNtasksPerGpu = true
		case directive.Matches(flag, "--mem"):
			memStr, _ = directive.Value(flag, "--mem")
			consumed = !slurmZero(memStr)
		case directive.Matches(flag, "--mem-per-cpu"):
			memPerCpuStr, _ = directive.Value(flag, "--mem-per-cpu")
			consumed = !slurmZero(memPerCpuStr)
		case directive.Matches(flag, "--mem-per-gpu"):
			memPerGpuStr, _ = directive.Value(flag, "--mem-per-gpu")
		case directive.Matches(flag, "--time", "-t"):
			timeStr, _ = directive.Value(flag, "--time", "-t")
			if consumed = !slurmNoTimeLimit(timeStr); !consumed {
				timeStr = "0"
			}
		case flag == "--exclusive": // one with a value, such as =user, shares the node and passes through
			exclusive = true
		case directive.Matches(flag, "--nodelist", "-w"):
			nodelist, _ = directive.Value(flag, "--nodelist", "-w")
			hasNodelist = true
			consumed = false
		default:
			consumed = false
		}

		if parseErr != nil {
			return nil, directives, directive.ValueError(flag, parseErr)
		}
		if !consumed {
			unconsumed = append(unconsumed, flag)
		}
	}

	// ── Phase 2: Resolve in dependency order ─────────────────────────────────
	rs := &model.ResourceSpec{
		CpusPerRank:  defaults.CpusPerRank,
		RanksPerNode: defaults.RanksPerNode,
		Nodes:        defaults.Nodes,
		MemPerNodeMB: defaults.MemPerNodeMB,
		Time:         defaults.Time,
		Exclusive:    exclusive,
	}

	// Conflict Check
	if gpuPerTaskStr != "" && hasNtasksPerGpu {
		return nil, directives, errors.New("--gpus-per-task and --ntasks-per-gpu are mutually exclusive")
	}

	// 1. Nodes
	rs.Nodes = nodes
	rs.Given.Nodes = nodes > 0
	if hasNodelist {
		// A node list longer than --nodes raises the node count, and a file of names has none to count.
		if n, ok := slurmNodelistCount(nodelist); !ok || n > max(rs.Nodes, 1) {
			return nil, directives, fmt.Errorf("--nodelist %q is a file or names more nodes than --nodes", nodelist)
		}
	}

	// A total and a share for each rank give the number of ranks.
	if gpuTotalStr != "" && gpuPerTaskStr != "" && !hasTotalNtasks && !hasNtasksPerNode {
		total, errTotal := parseSlurmGpu(gpuTotalStr)
		each, errEach := parseSlurmGpu(gpuPerTaskStr)
		if errTotal == nil && errEach == nil && each.Count > 0 && total.Count%each.Count == 0 {
			totalNtasks, hasTotalNtasks = total.Count/each.Count, true
		}
	}

	// 2. GPU Resolution
	gpuOfAllNodes := false
	// Slurm spreads several ranks with no node count as it likes, so their GPUs keep the form they were asked for in.
	switch {
	case gpuGresStr != "":
		gpu, err := parseSlurmGpu(gpuGresStr)
		if err != nil {
			return nil, directives, fmt.Errorf("invalid --gres value %q: %w", gpuGresStr, err)
		}
		if rs.Nodes <= 0 && totalNtasks <= 1 {
			rs.Nodes = 1
		}
		rs.Gpu = gpu
	case gpuPerNodeStr != "":
		gpu, err := parseSlurmGpu(gpuPerNodeStr)
		if err != nil {
			return nil, directives, fmt.Errorf("invalid --gpus-per-node value %q: %w", gpuPerNodeStr, err)
		}
		if rs.Nodes <= 0 && totalNtasks <= 1 {
			rs.Nodes = 1
		}
		rs.Gpu = gpu
	case gpuTotalStr != "":
		gpu, err := parseSlurmGpu(gpuTotalStr)
		if err != nil {
			return nil, directives, fmt.Errorf("invalid --gpus value %q: %w", gpuTotalStr, err)
		}
		switch {
		case rs.Nodes <= 0 && (totalNtasks > 1 || !hasTotalNtasks && ntasksPerGpu*gpu.Count > 1):
			gpu.Per = model.GpuPerJob
		case rs.Nodes <= 0:
			// One process uses the GPUs of one node only, so they are all on it.
			rs.Nodes = 1
		default:
			if gpu.Count%rs.Nodes != 0 {
				return nil, directives, fmt.Errorf("--gpus=%d not divisible by --nodes=%d", gpu.Count, rs.Nodes)
			}
			gpu.Count /= rs.Nodes
			gpuOfAllNodes = true
		}
		rs.Gpu = gpu
	}

	// 3. Tasks
	// We want to calculate explicitly how many Ranks we have.
	if hasTotalNtasks {
		rs.Ranks = totalNtasks
		if hasNtasksPerNode {
			rs.RanksPerNode = ntasksPerNode
		} else if rs.Nodes > 0 {
			if totalNtasks%rs.Nodes == 0 {
				rs.RanksPerNode = totalNtasks / rs.Nodes
			} else if rs.Gpu != nil || gpuPerTaskStr != "" {
				return nil, directives, fmt.Errorf("--ntasks=%d not evenly divisible by --nodes=%d with GPU specs", totalNtasks, rs.Nodes)
			} else {
				// Non-divisible: use ceiling to ensure all tasks fit; this matches memory allocation logic.
				rs.RanksPerNode = (totalNtasks + rs.Nodes - 1) / rs.Nodes
			}
		} else {
			rs.RanksPerNode = 0 // no node constraint: free distribution
		}
	} else if hasNtasksPerGpu {
		if rs.Gpu != nil {
			rs.Ranks = ntasksPerGpu * max(rs.Nodes, 1) * rs.Gpu.Count
		} else {
			return nil, directives, errors.New("--ntasks-per-gpu requires a GPU spec")
		}
	} else if hasNtasksPerNode {
		rs.RanksPerNode = ntasksPerNode
	}
	rs.Given.RanksPerNode = hasNtasksPerNode || hasNtasksPerGpu
	if gpuOfAllNodes && rs.IsMPI() {
		rs.Gpu.Count, rs.Gpu.Per = rs.Gpu.Count*rs.Nodes, model.GpuPerJob
	}

	// GPUs for each rank. One rank has those of its node.
	if gpuPerTaskStr != "" {
		gpu, err := parseSlurmGpu(gpuPerTaskStr)
		if err != nil {
			return nil, directives, fmt.Errorf("invalid --gpus-per-task value %q: %w", gpuPerTaskStr, err)
		}
		if rs.IsMPI() {
			gpu.Per = model.GpuPerRank
		}
		rs.Gpu = gpu
	}

	// 4. CPU (depends on task distribution or GPUs)
	if hasCpusPerTask {
		rs.CpusPerRank = cpusPerTask
	} else if hasCpusPerGpu {
		if rs.Gpu == nil {
			return nil, directives, errors.New("--cpus-per-gpu requires a GPU spec")
		}
		gpus, perNode := rs.GpusPerNode()
		perNode = perNode && rs.Nodes > 0
		if !perNode {
			gpus = rs.Gpu.Count
		}
		rs.CpusPerRank = cpusPerGpu * gpus
		if rs.Nodes <= 0 && rs.Gpu.Per == model.GpuPerNode && rs.IsMPI() {
			return nil, directives, errors.New("--cpus-per-gpu with several ranks and GPUs per node requires --nodes")
		}
		if rs.Gpu.Per == model.GpuPerJob && !perNode {
			if rs.CpusPerRank%rs.Ranks != 0 {
				return nil, directives, fmt.Errorf("--cpus-per-gpu=%d with %d GPUs does not divide over %d ranks", cpusPerGpu, rs.Gpu.Count, rs.Ranks)
			}
			rs.CpusPerRank /= rs.Ranks
		}
		// If MPI tasks spread things out, we need to divide CPUs evenly among tasks
		// on that node. If RanksPerNode is defined, we divide.
		ranksUsed := rs.RanksPerNode
		if ranksUsed == 0 && rs.Nodes > 0 && rs.Ranks > 0 {
			ranksUsed = rs.Ranks / rs.Nodes
		}
		if ranksUsed > 0 && (perNode || rs.Gpu.Per == model.GpuPerNode) {
			rs.CpusPerRank /= ranksUsed
		}
		if rs.CpusPerRank < 1 {
			rs.CpusPerRank = 1
		}
	} else {
		// New logic mandates fallback to 1 if not set
		if rs.CpusPerRank <= 0 {
			rs.CpusPerRank = 1
		}
	}

	// 5. Memory — three forms, resolved after CPU and GPU.
	switch {
	case memStr != "":
		mem, err := directive.ParseMemoryMB(memStr)
		if err != nil {
			return nil, directives, fmt.Errorf("invalid --mem value %q: %w", memStr, err)
		}
		rs.MemPerNodeMB = mem
	case memPerCpuStr != "":
		memPerCpu, err := directive.ParseMemoryMB(memPerCpuStr)
		if err != nil {
			return nil, directives, fmt.Errorf("invalid --mem-per-cpu value %q: %w", memPerCpuStr, err)
		}
		rs.MemPerCpuMB = memPerCpu
		rs.MemPerNodeMB = 0 // clear default so GetMemPerNodeMB() derives correctly
	case memPerGpuStr != "":
		if rs.Gpu == nil {
			return nil, directives, errors.New("--mem-per-gpu requires a GPU spec")
		}
		memPerGpu, err := directive.ParseMemoryMB(memPerGpuStr)
		if err != nil {
			return nil, directives, fmt.Errorf("invalid --mem-per-gpu value %q: %w", memPerGpuStr, err)
		}
		mem, cpus := memPerGpu*int64(rs.Gpu.Count), int64(rs.CpusPerRank)
		perNode, known := rs.GpusPerNode()
		switch {
		case known:
			rs.MemPerNodeMB = memPerGpu * int64(perNode)
		case rs.Gpu.Per == model.GpuPerJob:
			cpus *= int64(rs.Ranks)
			fallthrough
		default:
			rs.MemPerCpuMB, rs.MemPerNodeMB = (mem+cpus-1)/cpus, 0
		}
	}

	// 6. Time (independent).
	if timeStr != "" {
		t, err := readSlurmTime(timeStr)
		if err != nil {
			return nil, directives, fmt.Errorf("invalid --time value %q: %w", timeStr, err)
		}
		rs.Time = t
	}

	return rs, unconsumed, nil
}
