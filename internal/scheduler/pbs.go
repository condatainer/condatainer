package scheduler

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/utils/units"
)

var pbsKind = &Kind{
	Type:   SchedulerPBS,
	submit: "qsub",
	refuse: refuseOtherQsub,
	open:   func(bin string) Client { return newPbsClient(bin) },
	env:    jobenv.PBS,

	JobID:        func() string { return os.Getenv(jobenv.PBS.JobID) },
	Resources:    pbsJobResources,
	JobIDExpr:    "${" + jobenv.PBS.JobID + "}",
	NodeNameExpr: `$(head -n 1 "$PBS_NODEFILE" 2>/dev/null)`,

	MultiRank: true, LogsIntoFolder: true,

	parse:  parsePbs,
	prefix: "#PBS",
	controlFlags: map[string][]string{
		"#NAME":      {"-N"},
		"#OUTPUT":    {"-o"},
		"#ERROR":     {"-e"},
		"#PARTITION": {"-q"},
		"#ACCOUNT":   {"-A"},
	},
	dependencies: []string{DependencyAfterOK, DependencyAfterNotOK, DependencyAfterAny},
	script: scriptParts{
		ext: ".pbs", directives: pbsDirectives, setWorkDir: true,
		// An array of one task is a plain job, with neither variable.
		jobID: "$PBS_JOBID", arrayJobID: "${PBS_ARRAY_ID:-$PBS_JOBID}", arrayIndex: "${PBS_ARRAY_INDEX:-1}",
	},
}

// qsubChecks holds what refuseOtherQsub said of each path, so the command runs once in a process.
var qsubChecks sync.Map

// refuseOtherQsub reports that a qsub is not PBS Pro's or OpenPBS's. LSF, Grid Engine and Torque each have one.
//   - pbs_rstat beside it is only PBS's, and qconf only Grid Engine's, so neither case runs the command.
//   - Any other is asked for its version, which PBS alone answers with pbs_version. Torque answers too, and exits 0.
func refuseOtherQsub(bin string) error {
	if siblingBin(bin, "pbs_rstat") != "" {
		return nil
	}
	if siblingBin(bin, "qconf") != "" {
		return fmt.Errorf("%w: %s is Grid Engine's", ErrSchedulerUnsupported, bin)
	}
	if known, ok := qsubChecks.Load(bin); ok {
		err, _ := known.(error)
		return err
	}
	var refused error
	out, err := runCommand(context.Background(), "PBS", "get-version", bin, "--version")
	var timeout *TimeoutError
	switch text := string(out); {
	case strings.Contains(text, "pbs_version"):
	case errors.As(err, &timeout):
		refused = fmt.Errorf("%w: %s --version did not answer in %s", ErrSchedulerUnsupported, bin, timeout.Timeout)
	case strings.HasPrefix(strings.TrimSpace(text), "Version:"):
		refused = fmt.Errorf("%w: %s is Torque's", ErrSchedulerUnsupported, bin)
	default:
		refused = fmt.Errorf("%w: %s is not PBS Pro's or OpenPBS's", ErrSchedulerUnsupported, bin)
	}
	qsubChecks.Store(bin, refused)
	return refused
}

// pbsChunkSpec holds the parsed resource values for a single PBS select chunk.
type pbsChunkSpec struct {
	count    int
	ncpus    int
	mpiprocs int
	// ompthreads is 0 when the chunk does not set it.
	ompthreads int
	memMB      int64
	ngpus      int
	// extra is the key=value parts outside the spec, in order and joined by ":".
	extra string
}

// parsePbsChunk parses a single PBS select chunk string (e.g. "2:ncpus=4:mpiprocs=2:mem=8gb").
// The leading node count is optional. A key other than ncpus, mpiprocs, ompthreads, mem and ngpus
// is kept as written in extra. A part that is not key=value is an error.
func parsePbsChunk(chunkStr string) (pbsChunkSpec, error) {
	chunk := pbsChunkSpec{count: 1, ncpus: 1, mpiprocs: 1}
	parts := strings.Split(chunkStr, ":")
	i := 1
	if n, err := strconv.Atoi(parts[0]); err == nil {
		chunk.count = n
	} else {
		i = 0 // no leading node count
	}
	for _, part := range parts[i:] {
		switch {
		case strings.HasPrefix(part, "ncpus="):
			v, err := strconv.Atoi(strings.TrimPrefix(part, "ncpus="))
			if err != nil {
				return chunk, fmt.Errorf("invalid ncpus value %q: %w", part, err)
			}
			chunk.ncpus = v
		case strings.HasPrefix(part, "mpiprocs="):
			v, err := strconv.Atoi(strings.TrimPrefix(part, "mpiprocs="))
			if err != nil {
				return chunk, fmt.Errorf("invalid mpiprocs value %q: %w", part, err)
			}
			chunk.mpiprocs = v
		case strings.HasPrefix(part, "ompthreads="):
			v, err := strconv.Atoi(strings.TrimPrefix(part, "ompthreads="))
			if err != nil {
				return chunk, fmt.Errorf("invalid ompthreads value %q: %w", part, err)
			}
			chunk.ompthreads = v
		case strings.HasPrefix(part, "mem="):
			v, err := parseMemoryMB(strings.TrimPrefix(part, "mem="))
			if err != nil {
				return chunk, fmt.Errorf("invalid mem value %q: %w", part, err)
			}
			chunk.memMB = v
		case strings.HasPrefix(part, "ngpus="):
			v, err := strconv.Atoi(strings.TrimPrefix(part, "ngpus="))
			if err != nil {
				return chunk, fmt.Errorf("invalid ngpus value %q: %w", part, err)
			}
			chunk.ngpus = v
		default:
			if key, value, ok := strings.Cut(part, "="); !ok || key == "" || value == "" {
				return chunk, fmt.Errorf("invalid select resource %q; resource directives not parsed", part)
			}
			if chunk.extra != "" {
				chunk.extra += ":"
			}
			chunk.extra += part
		}
	}
	return chunk, nil
}

// checkOmpThreads accepts a chunk whose ompthreads is unset or equals its CPUs per rank, the value
// the writer emits for a multi-rank chunk. Any other value has no field in ResourceSpec.
func checkOmpThreads(chunk pbsChunkSpec, cpusPerRank int) error {
	if chunk.ompthreads != 0 && chunk.ompthreads != cpusPerRank {
		return fmt.Errorf("ompthreads=%d differs from the %d CPUs per rank; resource directives not parsed", chunk.ompthreads, cpusPerRank)
	}
	return nil
}

// parsePbsWalltime parses a PBS time, [[HH:]MM:]SS[.ms].
//   - The last field is seconds: "90" is 90 seconds and "1:30" is 1 minute 30 seconds.
//   - Fields are non-negative integers. A fraction on the seconds is dropped.
func parsePbsWalltime(value string) (time.Duration, error) {
	value = strings.TrimSpace(value)
	if i := strings.IndexByte(value, '.'); i >= 0 {
		frac := value[i+1:]
		if frac == "" || strings.Trim(frac, "0123456789") != "" {
			return 0, fmt.Errorf("invalid fraction %q", frac)
		}
		value = value[:i]
	}
	fields := strings.Split(value, ":")
	if len(fields) > 3 {
		return 0, fmt.Errorf("expected [[HH:]MM:]SS")
	}
	var seconds int64
	for _, f := range fields {
		if f == "" || strings.Trim(f, "0123456789") != "" {
			return 0, fmt.Errorf("invalid field %q", f)
		}
		n, err := strconv.ParseInt(f, 10, 64)
		if err != nil {
			return 0, err
		}
		seconds = seconds*60 + n
	}
	return time.Duration(seconds) * time.Second, nil
}

// parsePbs reads the directives of a script.
func parsePbs(scriptPath string, lines []string) (*ScriptSpecs, error) {
	lines = headerLines(scriptPath, lines, pbsDirectiveLines)
	return parseScript(scriptPath, lines, pbsDirectiveLines, parsePbsControl, parsePbsResources)
}

var pbsDirectiveRe = regexp.MustCompile(`^\s*#PBS\s+(.+)$`)

// pbsAttached is a short qsub option that takes a value, with the value joined to it.
var pbsAttached = regexp.MustCompile(`^-[aAcCejJklmMNopPqrRSuvW][^\s=]`)

// pbsDirectiveLines returns the options of the #PBS lines, one each.
func pbsDirectiveLines(lines []string) []string {
	var out []string
	for _, line := range lines {
		if m := pbsDirectiveRe.FindStringSubmatch(line); m != nil {
			out = append(out, splitDirective(stripInlineComment(m[1]), pbsAttached)...)
		}
	}
	return out
}

// parsePbsControl consumes PBS job control directives (name, I/O, email) from the directive list.
//   - Returns the populated RuntimeConfig, unconsumed directives, and any critical error.
//   - PBS control fields never hard-fail — unknown or malformed control flags are passed through.
func parsePbsControl(directives []string) (RuntimeConfig, []string, error) {
	var rc RuntimeConfig
	var unconsumed []string

	for _, flag := range directives {
		consumed := true
		switch {
		case flagMatches(flag, "-N"):
			rc.JobName, _ = flagValue(flag, "-N")
		case flagMatches(flag, "-o"):
			v, _ := flagValue(flag, "-o")
			rc.Stdout = unquotePath(v)
		case flagMatches(flag, "-e"):
			v, _ := flagValue(flag, "-e")
			rc.Stderr = unquotePath(v)
		case flagMatches(flag, "-q"):
			rc.Partition, _ = flagValue(flag, "-q")
		case flagMatches(flag, "-A"):
			rc.Account, _ = flagValue(flag, "-A")
		case flagMatches(flag, "-M"):
			rc.MailUser, _ = flagValue(flag, "-M")
		case flagMatches(flag, "-m"):
			mailOpts, _ := flagValue(flag, "-m")
			if mailOpts == "n" {
				rc.EmailOnBegin = false
				rc.EmailOnEnd = false
				rc.EmailOnFail = false
			} else {
				for _, c := range mailOpts {
					switch c {
					case 'a': // abort/fail
						rc.EmailOnFail = true
					case 'b': // begin
						rc.EmailOnBegin = true
					case 'e': // end
						rc.EmailOnEnd = true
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

// parsePbsResources consumes PBS resource directives from the directive list.
//   - Returns a populated ResourceSpec and any unconsumed directives.
//   - Returns a nil ResourceSpec and the reason on any parse error (unparsed).
func parsePbsResources(directives []string) (*ResourceSpec, []string, error) {
	defaults := GetSpecDefaults()
	rs := &ResourceSpec{
		CpusPerTask:  defaults.CpusPerTask,
		TasksPerNode: defaults.TasksPerNode,
		Nodes:        defaults.Nodes,
		MemPerNodeMB: defaults.MemPerNodeMB,
		Time:         defaults.Time,
	}

	var unconsumed []string

	for _, flag := range directives {
		// Exclusive node access: -x
		if flag == "-x" {
			rs.Exclusive = true
			continue
		}
		// Only -l flags carry resource specifications
		if !strings.HasPrefix(flag, "-l ") {
			unconsumed = append(unconsumed, flag)
			continue
		}

		resourceStr := strings.TrimSpace(strings.TrimPrefix(flag, "-l"))
		rest, err := parsePbsResourceList(resourceStr, rs)
		if err != nil {
			return nil, directives, directiveError(flag, err)
		}
		if len(rest) > 0 {
			unconsumed = append(unconsumed, "-l "+strings.Join(rest, ","))
		}
	}

	// PBS always requires at least 1 node; if no select=/nodes= directive was found,
	// default to 1 (single-node job).
	if rs.Nodes <= 0 {
		rs.Nodes = 1
	}

	return rs, unconsumed, nil
}

// parsePbsResourceList parses PBS -l resource specifications
// Examples:
//   - select=1:ncpus=4:mem=8gb
//   - walltime=01:00:00
//   - ngpus=1
//   - nodes=1:ppn=4:ncpus:2 (reject the nodes directive)
//
// rest is the resources with no field in the spec, such as place=scatter, which pass through as written.
func parsePbsResourceList(resourceStr string, rs *ResourceSpec) (rest []string, err error) {
	// Split by comma, but be careful with select= which can have colons
	resources := strings.Split(resourceStr, ",")

	for _, res := range resources {
		res = strings.TrimSpace(res)
		if res == "" {
			continue
		}

		// Handle select=N:ncpus=M:mpiprocs=P:mem=X[+N2:ncpus=M2:mpiprocs=P2:...] format
		// The "+" separates chunk groups for heterogeneous jobs.
		// Just need to make sure that PerTask resources are uniform across chunks; total Nodes and Ntasks can be aggregated.
		if strings.HasPrefix(res, "select=") {
			selectBody := strings.TrimPrefix(res, "select=")
			chunkStrs := strings.Split(selectBody, "+")

			chunks := make([]pbsChunkSpec, 0, len(chunkStrs))
			for _, chunkStr := range chunkStrs {
				chunk, err := parsePbsChunk(chunkStr)
				if err != nil {
					return nil, err
				}
				chunks = append(chunks, chunk)
			}

			if len(chunks) == 0 {
				continue
			}

			if len(chunks) > 1 {
				// Multi-chunk select= ("+" groups for heterogeneous jobs).
				// CpusPerTask must be uniform across all chunks. Memory must be uniform either per CPU
				// or per node, the two forms ResourceSpec holds. If so, aggregate node counts and fully
				// populate ResourceSpec (parsed). If not, return a plain error to leave the script unparsed.
				for _, chunk := range chunks {
					if chunk.ngpus > 0 {
						return nil, fmt.Errorf("ngpus= inside multi-chunk (+) select is not supported")
					}
				}
				firstMPI := max(chunks[0].mpiprocs, 1)
				if chunks[0].ncpus%firstMPI != 0 {
					return nil, fmt.Errorf("ncpus=%d not divisible by mpiprocs=%d in first chunk", chunks[0].ncpus, firstMPI)
				}
				firstCpusPerTask := chunks[0].ncpus / firstMPI
				if err := checkOmpThreads(chunks[0], firstCpusPerTask); err != nil {
					return nil, err
				}
				memPerCpu := func(c pbsChunkSpec) int64 {
					if c.memMB > 0 && c.ncpus > 0 {
						return c.memMB / int64(c.ncpus)
					}
					return 0
				}
				firstMemPerCpuMB := memPerCpu(chunks[0])
				perCpuUniform := true
				perNodeUniform := chunks[0].memMB > 0
				for _, chunk := range chunks[1:] {
					nMPI := max(chunk.mpiprocs, 1)
					if chunk.ncpus%nMPI != 0 {
						return nil, fmt.Errorf("ncpus=%d not divisible by mpiprocs=%d in multi-chunk select", chunk.ncpus, nMPI)
					}
					if chunk.ncpus/nMPI != firstCpusPerTask {
						return nil, fmt.Errorf("non-uniform CpusPerTask across + chunks (%d vs %d)", chunk.ncpus/nMPI, firstCpusPerTask)
					}
					if err := checkOmpThreads(chunk, firstCpusPerTask); err != nil {
						return nil, err
					}
					if chunk.extra != chunks[0].extra {
						return nil, fmt.Errorf("select resources differ across + chunks (%q vs %q)", chunk.extra, chunks[0].extra)
					}
					perCpuUniform = perCpuUniform && memPerCpu(chunk) == firstMemPerCpuMB
					perNodeUniform = perNodeUniform && chunk.memMB == chunks[0].memMB
				}
				if !perCpuUniform && !perNodeUniform {
					return nil, fmt.Errorf("memory across + chunks is neither the same per CPU nor the same per node")
				}
				// CpusPerTask and memory are uniform: aggregate and populate ResourceSpec.
				totalNodes, totalTasks := 0, 0
				for _, chunk := range chunks {
					totalNodes += chunk.count
					totalTasks += chunk.count * max(chunk.mpiprocs, 1)
				}
				rs.Nodes = totalNodes
				rs.Ntasks = totalTasks
				// Set TasksPerNode to ceiling for cross-scheduler translation consistency
				// (Generation will reconstruct the exact multi-chunk layout)
				if totalNodes > 0 && totalTasks > 0 {
					rs.TasksPerNode = (totalTasks + totalNodes - 1) / totalNodes // ceiling division
				} else {
					rs.TasksPerNode = 0
				}
				rs.CpusPerTask = firstCpusPerTask
				rs.SelectExtra = chunks[0].extra
				if perCpuUniform {
					rs.MemPerCpuMB = firstMemPerCpuMB
					rs.MemPerNodeMB = 0 // clear default so MemPerCpuMB takes effect
				} else {
					rs.MemPerCpuMB = 0
					rs.MemPerNodeMB = chunks[0].memMB
				}
			} else {
				// Single-chunk select=: fully populate ResourceSpec.
				rs.Nodes = chunks[0].count
				firstNTasks := max(chunks[0].mpiprocs, 1)
				rs.TasksPerNode = firstNTasks
				rs.Ntasks = rs.Nodes * firstNTasks
				if chunks[0].ncpus%firstNTasks != 0 {
					return nil, fmt.Errorf("ncpus=%d not evenly divisible by mpiprocs=%d; resource directives not parsed", chunks[0].ncpus, firstNTasks)
				}
				rs.CpusPerTask = chunks[0].ncpus / firstNTasks
				if err := checkOmpThreads(chunks[0], rs.CpusPerTask); err != nil {
					return nil, err
				}
				rs.MemPerNodeMB = chunks[0].memMB
				rs.SelectExtra = chunks[0].extra
				if chunks[0].ngpus > 0 {
					rs.Gpu = &GpuSpec{Type: "gpu", Count: chunks[0].ngpus}
				}
			}
			continue
		}

		// Reject legacy nodes=N:ppn=M format to leave the script unparsed
		if strings.HasPrefix(res, "nodes=") {
			return nil, fmt.Errorf("old style nodes=... directives are not supported; please use select=... syntax")
		}

		used, err := parsePbsResource(res, rs)
		if err != nil {
			return nil, err
		}
		if !used {
			rest = append(rest, res)
		}
	}

	return rest, nil
}

// parsePbsResource parses a single resource=value specification and reports whether the spec holds all of it.
//   - A place= that says more than excl also sets Exclusive, for another scheduler.
//   - Old Torque-style standalone resources (ncpus=, mem=, ngpus=, nodes=) are rejected here to leave the script unparsed, just like nodes= in parsePbsResourceList.
func parsePbsResource(res string, rs *ResourceSpec) (used bool, err error) {
	parts := strings.SplitN(res, "=", 2)
	if len(parts) != 2 {
		return false, nil
	}

	key := strings.TrimSpace(parts[0])
	value := strings.TrimSpace(parts[1])

	switch key {
	case "walltime":
		dur, err := parsePbsWalltime(value)
		if err != nil {
			return false, fmt.Errorf("invalid walltime value %q: %w", value, err)
		}
		rs.Time = dur
		return true, nil

	case "place":
		rs.Exclusive = rs.Exclusive || strings.Contains(value, "excl")
		return value == "excl", nil

	case "ncpus", "mem", "ngpus", "gpus", "procs", "pmem", "pvmem":
		// Old Torque-style standalone resource directives are not supported in PBS Pro.
		// These must be specified inside a select= chunk (e.g. select=1:ncpus=4:mem=8gb).
		return false, fmt.Errorf("old-style standalone -l %s= is not supported in PBS Pro; use select= syntax", key)
	}

	return false, nil
}

// pbsDirectives are the #PBS lines of a job, without the prefix.
func pbsDirectives(job *JobSpec) ([]string, error) {
	specs := job.Specs
	if len(specs.Control.ExcludedNodes()) > 0 {
		return nil, fmt.Errorf("%w: PBS has no directive for it; clear scheduler.exclude_nodes and --exclude-nodes to submit", ErrExcludeNodesUnsupported)
	}
	var d directiveLines

	// Write the directives not consumed by Spec or Control
	for _, flag := range specs.RemainingFlags {
		d.add("%s", flag)
	}
	// The job gets the whole submit environment. A script's own -v only adds.
	if !slices.Contains(specs.RemainingFlags, "-V") {
		d.add("-V")
	}

	// Write RuntimeConfig directives
	ctrl := specs.Control
	if ctrl.JobName != "" {
		// PBS may limit job names to 15 characters; truncate if necessary to avoid qsub rejections.
		jobName := ctrl.JobName
		if len(jobName) > 15 {
			jobName = jobName[:15]
		}
		d.add("-N %s", jobName)
	}
	// One file for both streams is -j oe. Two -o and -e of one path make the later copy replace the earlier.
	mergeOutput := ctrl.Stdout != "" && ctrl.AbsStdout() == ctrl.AbsStderr()
	if ctrl.Stdout != "" {
		d.add("-o %s", directivePath(ctrl.AbsStdout()))
	}
	if mergeOutput {
		d.add("-j oe")
	} else if ctrl.Stderr != "" {
		d.add("-e %s", directivePath(ctrl.AbsStderr()))
	}
	if ctrl.Partition != "" {
		d.add("-q %s", ctrl.Partition)
	}
	if ctrl.Account != "" {
		d.add("-A %s", ctrl.Account)
	}

	// Write ResourceSpec directives (only when the resources parsed)
	if specs.Spec != nil {
		rs := specs.Spec

		// Generate select= directive when node count or task distribution is specified.
		if rs.TasksPerNode > 0 || rs.Nodes > 0 {
			nodes := rs.Nodes
			if nodes <= 0 {
				// Nodes unspecified: safe to default to 1 for single-rank jobs.
				// Multi-rank jobs need an explicit node count to distribute correctly.
				if rs.IsMPI() {
					return nil, fmt.Errorf("PBS needs a node count when ranks per node is set (%d ranks, no nodes)", rs.GetNtasks())
				}
				nodes = 1
			}
			cpuPerTask := rs.CpusPerTask
			if cpuPerTask < 1 {
				cpuPerTask = 1
			}
			// Infer tasksPerNode when Ntasks divides evenly into Nodes.
			tasksPerNode := rs.TasksPerNode
			if tasksPerNode <= 0 && rs.Ntasks > 0 && nodes > 0 && rs.Ntasks%nodes == 0 {
				tasksPerNode = rs.Ntasks / nodes
			}

			// Non-uniform distribution: Ntasks explicitly set and not divisible by Nodes. Two chunks.
			//   - Full nodes with ceil(Ntasks/Nodes) ranks, then one node with the rest, when they fill the nodes exactly.
			//   - Otherwise the remainder nodes have one rank more than the others, and a node with no rank is left out.
			if rs.Ntasks > 0 && nodes > 0 && rs.Ntasks%nodes != 0 {
				if rs.Gpu != nil && rs.Gpu.Count > 0 {
					return nil, fmt.Errorf("PBS GPU jobs need the same ranks on every node (%d ranks over %d nodes)", rs.Ntasks, nodes)
				}
				bigTasks := (rs.Ntasks + nodes - 1) / nodes
				bigNodes := rs.Ntasks / bigTasks
				smallTasks := rs.Ntasks % bigTasks
				smallNodes := nodes - bigNodes
				if smallTasks == 0 || smallNodes != 1 {
					smallTasks = rs.Ntasks / nodes
					bigTasks = smallTasks + 1
					bigNodes = rs.Ntasks % nodes
					smallNodes = nodes - bigNodes
				}
				memFor := func(tasks int) int64 {
					if rs.MemPerCpuMB > 0 {
						return rs.MemPerCpuMB * int64(cpuPerTask*tasks)
					}
					return rs.MemPerNodeMB
				}
				chunks := pbsSelectChunkBody(bigNodes, cpuPerTask*bigTasks, bigTasks, memFor(bigTasks), rs.SelectExtra)
				if smallTasks > 0 {
					chunks += "+" + pbsSelectChunkBody(smallNodes, cpuPerTask*smallTasks, smallTasks, memFor(smallTasks), rs.SelectExtra)
				}
				d.add("-l select=%s", chunks)
			} else {
				// Uniform distribution: single-chunk select=.
				if tasksPerNode <= 0 {
					tasksPerNode = 1
				}
				// Compute mem per node using local tasksPerNode (may be inferred above).
				var memMB int64
				if rs.MemPerCpuMB > 0 {
					memMB = rs.MemPerCpuMB * int64(cpuPerTask*tasksPerNode)
				} else if rs.MemPerNodeMB > 0 {
					memMB = rs.MemPerNodeMB
				}
				// Generate resource specification: select=N:ncpus=M[:mpiprocs=P:ompthreads=C][:mem=Xmb][:ngpus=G][:extra]
				selectParts := []string{fmt.Sprintf("select=%d", nodes)}
				if rs.CpusPerTask > 0 || tasksPerNode > 1 {
					selectParts = append(selectParts, fmt.Sprintf("ncpus=%d", cpuPerTask*tasksPerNode))
				}
				if tasksPerNode > 1 {
					selectParts = append(selectParts, fmt.Sprintf("mpiprocs=%d", tasksPerNode), fmt.Sprintf("ompthreads=%d", cpuPerTask))
				}
				if memMB > 0 {
					selectParts = append(selectParts, fmt.Sprintf("mem=%dmb", memMB))
				}
				if rs.Gpu != nil && rs.Gpu.Count > 0 {
					selectParts = append(selectParts, fmt.Sprintf("ngpus=%d", rs.Gpu.Count))
				}
				if rs.SelectExtra != "" {
					selectParts = append(selectParts, rs.SelectExtra)
				}
				d.add("-l %s", strings.Join(selectParts, ":"))
			}
		} else {
			// TasksPerNode=0 and Nodes=0: either an unparsed multi-chunk job
			// (non-uniform CpusPerTask/MemPerCpu across chunks), or a single-rank
			// job with no node specification.
			// Unparsed: original -l select=...+... is in RemainingFlags (written above).
			isMultiChunk := false
			for _, f := range specs.RemainingFlags {
				if strings.Contains(f, "select=") {
					isMultiChunk = true
					break
				}
			}
			if !isMultiChunk {
				// Ranks with no node count: one chunk per rank, placed as the site's default place says.
				if ranks := rs.GetNtasks(); ranks > 1 {
					if rs.Gpu != nil && rs.Gpu.Count > 0 {
						return nil, fmt.Errorf("PBS GPU jobs need a node count (%d ranks, no nodes)", ranks)
					}
					cpuPerTask := max(rs.CpusPerTask, 1)
					d.add("-l select=%s", pbsSelectChunkBody(ranks, cpuPerTask, 1, rs.GetMemPerTaskMB(), rs.SelectExtra))
				} else {
					// Single task (Ntasks=0 or 1): default to select=1.
					cpuPerTask := rs.CpusPerTask
					if cpuPerTask < 1 {
						cpuPerTask = 1
					}
					var memMB int64
					if rs.MemPerCpuMB > 0 {
						memMB = rs.MemPerCpuMB * int64(cpuPerTask)
					} else if rs.MemPerNodeMB > 0 {
						memMB = rs.MemPerNodeMB
					}
					selectParts := []string{"select=1"}
					if cpuPerTask > 1 {
						selectParts = append(selectParts, fmt.Sprintf("ncpus=%d", cpuPerTask))
					}
					if memMB > 0 {
						selectParts = append(selectParts, fmt.Sprintf("mem=%dmb", memMB))
					}
					if rs.Gpu != nil && rs.Gpu.Count > 0 {
						selectParts = append(selectParts, fmt.Sprintf("ngpus=%d", rs.Gpu.Count))
					}
					if rs.SelectExtra != "" {
						selectParts = append(selectParts, rs.SelectExtra)
					}
					d.add("-l %s", strings.Join(selectParts, ":"))
				}
			}
		}

		if rs.Time > 0 {
			d.add("-l walltime=%s", units.FormatHMS(rs.Time))
		}
		hasPlace := slices.ContainsFunc(specs.RemainingFlags, func(flag string) bool {
			return strings.HasPrefix(flag, "-l ") && strings.Contains(flag, "place=")
		})
		if rs.Exclusive && !hasPlace {
			d.add("-l place=excl")
		}
	}

	// Add email notifications if specified
	if ctrl.EmailOnBegin || ctrl.EmailOnEnd || ctrl.EmailOnFail {
		var mailOpts string
		if ctrl.EmailOnBegin {
			mailOpts += "b"
		}
		if ctrl.EmailOnEnd {
			mailOpts += "e"
		}
		if ctrl.EmailOnFail {
			mailOpts += "a"
		}
		d.add("-m %s", mailOpts)
	}
	if ctrl.MailUser != "" {
		d.add("-M %s", ctrl.MailUser)
	}

	// Array directive. PBS refuses a range of one task, which is submitted as a plain job.
	if job.Array != nil && job.Array.Count > 1 {
		d.add("-J %s", arrayRange(job.Array))
	}

	return d, nil
}

// pbsSelectChunkBody builds the body of a single PBS select chunk (without the "select=" prefix).
// Format: N[:ncpus=M][:mpiprocs=P:ompthreads=M/P][:mem=Xmb][:extra]
func pbsSelectChunkBody(count, ncpus, mpiprocs int, memMB int64, extra string) string {
	parts := []string{strconv.Itoa(count)}
	if ncpus > 0 {
		parts = append(parts, fmt.Sprintf("ncpus=%d", ncpus))
	}
	if mpiprocs > 1 {
		parts = append(parts, fmt.Sprintf("mpiprocs=%d", mpiprocs), fmt.Sprintf("ompthreads=%d", ncpus/mpiprocs))
	}
	if memMB > 0 {
		parts = append(parts, fmt.Sprintf("mem=%dmb", memMB))
	}
	if extra != "" {
		parts = append(parts, extra)
	}
	return strings.Join(parts, ":")
}

// parsePbsMemory parses PBS memory format (e.g., "8gb", "1024mb", "1048576kb")
func parsePbsMemory(memStr string) (int64, error) {
	memStr = strings.ToLower(strings.TrimSpace(memStr))

	var value int64
	var unit string

	n, err := fmt.Sscanf(memStr, "%d%s", &value, &unit)
	if err != nil && n == 0 {
		return 0, fmt.Errorf("invalid memory format: %s", memStr)
	}

	switch unit {
	case "tb":
		return value * 1024 * 1024 * 1024, nil // Return in KB
	case "gb":
		return value * 1024 * 1024, nil // Return in KB
	case "mb":
		return value * 1024, nil // Return in KB
	case "kb", "":
		return value, nil // Already in KB
	case "b":
		return value / 1024, nil // Convert to KB
	default:
		return value, nil
	}
}

// pbsJobResources reads allocated resources from PBS environment variables.
//   - Fields with value 0 were not exposed by PBS.
//   - PBS sets no variable with the job's memory, so MemPerNodeMB is never set.
//   - https://github.com/openpbs/openpbs/blob/master/doc/man1/pbs_resources.7B
func pbsJobResources() *ResourceSpec {
	if _, ok := os.LookupEnv(jobenv.PBS.Job); !ok {
		return nil
	}
	res := &ResourceSpec{}
	// NCPUS is the first select chunk's ompthreads, else its ncpus, which counts every rank on the node.
	// It is the CPUs of one rank for a job with one rank per chunk, such as an interactive allocation, or one that sets ompthreads.
	// A script CondaTainer generated exports the CPUs of one rank as NCPU, which CurrentJobResources reads first.
	// https://help.altair.com/2024.1.0/PBS%20Professional/PBSUserGuide2024.1.pdf#page=119
	if v := getEnvInt("NCPUS"); v != nil {
		res.CpusPerTask = *v
	}

	if n := jobGpuCount(); n != nil && *n > 0 {
		res.Gpu = &GpuSpec{Count: *n}
	}
	return res
}
