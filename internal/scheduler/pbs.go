package scheduler

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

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

// PbsScheduler implements the Scheduler interface for PBS
//
// NOTE: Only PBS Pro/OpenPBS is supported; Torque is not in the plan.
//
// EXPERIMENTAL: PBS is not tested on real clusters and may have edge cases. Feedback welcome.
type PbsScheduler struct {
	qsubBin           string
	qstatBin          string
	pbsnodesBin       string
	directiveRe       *regexp.Regexp
	jobIDRe           *regexp.Regexp
	cachedClusterInfo *ClusterInfo
}

// NewPbsScheduler runs PBS through its commands, from the absolute path of qsub.
func NewPbsScheduler(binPath string) *PbsScheduler {
	qstatCmd := siblingBin(binPath, "qstat")
	pbsnodesCmd := siblingBin(binPath, "pbsnodes")

	return &PbsScheduler{
		qsubBin:     binPath,
		qstatBin:    qstatCmd,
		pbsnodesBin: pbsnodesCmd,
		directiveRe: regexp.MustCompile(`^\s*#PBS\s+(.+)$`),
		jobIDRe:     regexp.MustCompile(`^(\d+\..*|^\d+)$`),
	}
}

// JobIDVar returns the name of the PBS job ID environment variable.
func (p *PbsScheduler) JobIDVar() string { return jobenv.PBS.JobID }

// GetCurrentJobID returns the PBS job ID of the currently running job, or "".
func (p *PbsScheduler) GetCurrentJobID() string { return os.Getenv(p.JobIDVar()) }

// JobIDEnvExpr is the whole job ID, server included ("123.server"), the form qsub prints and GetCurrentJobID reads.
func (p *PbsScheduler) JobIDEnvExpr() string { return "${" + p.JobIDVar() + "}" }

// NodeNameEnvExpr is the first host of the job's node file.
func (p *PbsScheduler) NodeNameEnvExpr() string { return `$(head -n 1 "$PBS_NODEFILE" 2>/dev/null)` }

// TmpDirVar returns the name of the PBS per-job node-local tmpdir env var.
func (p *PbsScheduler) TmpDirVar() string { return jobenv.PBS.TmpDir }

// GetTmpDir returns the PBS node-local tmp directory for the current job, or "".
func (p *PbsScheduler) GetTmpDir() string { return os.Getenv(p.TmpDirVar()) }

// JobExecCommand is unsupported: PBS has no command that runs a process in an existing job from outside it.
func (p *PbsScheduler) JobExecCommand(string) ([]string, error) { return nil, ErrExecUnsupported }

// IsAvailable checks if the PBS binary is present on this system.
func (p *PbsScheduler) IsAvailable() bool {
	return p.qsubBin != ""
}

// IsInsideJob returns true if the current process is running inside a PBS job.
func (p *PbsScheduler) IsInsideJob() bool {
	_, ok := os.LookupEnv(jobenv.PBS.Job)
	return ok
}

func (p *PbsScheduler) GetType() SchedulerType { return SchedulerPBS }
func (p *PbsScheduler) GetBinary() string      { return p.qsubBin }

// GetVersion returns the PBS version string, or "" on failure.
func (p *PbsScheduler) GetVersion(ctx context.Context) string {
	if p.qsubBin == "" {
		return ""
	}
	version, err := p.getPbsVersion(ctx)
	if err != nil {
		return ""
	}
	return version
}

// getPbsVersion attempts to get the PBS version
func (p *PbsScheduler) getPbsVersion(ctx context.Context) (string, error) {
	output, err := runCommand(ctx, "PBS", "get-version", p.qsubBin, "--version")
	if err != nil {
		return "", err
	}

	versionStr := strings.TrimSpace(string(output))
	return versionStr, nil
}

// ReadScriptSpecs parses #PBS directives from a build script
func (p *PbsScheduler) ReadScriptSpecs(scriptPath string) (*ScriptSpecs, error) {
	lines, err := readFileLines(scriptPath)
	if err != nil {
		return nil, err
	}
	return p.readLines(scriptPath, lines)
}

// readLines is ReadScriptSpecs on the lines of a script.
func (p *PbsScheduler) readLines(scriptPath string, lines []string) (*ScriptSpecs, error) {
	lines = headerLines(scriptPath, lines, p.extractDirectives)
	return parseScript(scriptPath, lines, p.extractDirectives, p.parseRuntimeConfig, p.parseResourceSpec)
}

// pbsAttached is a short qsub option that takes a value, with the value joined to it.
var pbsAttached = regexp.MustCompile(`^-[aAcCejJklmMNopPqrRSuvW][^\s=]`)

// extractDirectives returns the options of the #PBS lines, one each.
func (p *PbsScheduler) extractDirectives(lines []string) []string {
	var out []string
	for _, line := range lines {
		if m := p.directiveRe.FindStringSubmatch(line); m != nil {
			out = append(out, splitDirective(stripInlineComment(m[1]), pbsAttached)...)
		}
	}
	return out
}

// parseRuntimeConfig consumes PBS job control directives (name, I/O, email) from the directive list.
//   - Returns the populated RuntimeConfig, unconsumed directives, and any critical error.
//   - PBS control fields never hard-fail — unknown or malformed control flags are passed through.
func (p *PbsScheduler) parseRuntimeConfig(directives []string) (RuntimeConfig, []string, error) {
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

// parseResourceSpec consumes PBS resource directives from the directive list.
//   - Returns a populated ResourceSpec and any unconsumed directives.
//   - Returns a nil ResourceSpec and the reason on any parse error (unparsed).
func (p *PbsScheduler) parseResourceSpec(directives []string) (*ResourceSpec, []string, error) {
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
		rest, err := p.parseResourceList(resourceStr, rs)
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

// parseResourceList parses PBS -l resource specifications
// Examples:
//   - select=1:ncpus=4:mem=8gb
//   - walltime=01:00:00
//   - ngpus=1
//   - nodes=1:ppn=4:ncpus:2 (reject the nodes directive)
//
// rest is the resources with no field in the spec, such as place=scatter, which pass through as written.
func (p *PbsScheduler) parseResourceList(resourceStr string, rs *ResourceSpec) (rest []string, err error) {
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

		used, err := p.parseSingleResource(res, rs)
		if err != nil {
			return nil, err
		}
		if !used {
			rest = append(rest, res)
		}
	}

	return rest, nil
}

// parseSingleResource parses a single resource=value specification and reports whether the spec holds all of it.
//   - A place= that says more than excl also sets Exclusive, for another scheduler.
//   - Old Torque-style standalone resources (ncpus=, mem=, ngpus=, nodes=) are rejected here to leave the script unparsed, just like nodes= in parseResourceList.
func (p *PbsScheduler) parseSingleResource(res string, rs *ResourceSpec) (used bool, err error) {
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

// CreateScriptWithSpec generates a PBS batch script
func (p *PbsScheduler) CreateScriptWithSpec(jobSpec *JobSpec, outputDir string) (string, error) {
	specs := jobSpec.Specs
	if len(specs.Control.ExcludedNodes()) > 0 {
		return "", fmt.Errorf("%w: PBS has no directive for it; clear scheduler.exclude_nodes and --exclude-nodes to submit", ErrExcludeNodesUnsupported)
	}

	if err := checkJobLines(jobSpec, outputDir); err != nil {
		return "", err
	}

	// Create output directory if specified (scripts still live in outputDir)
	if outputDir != "" {
		if err := utils.MkdirAllShared(outputDir); err != nil {
			return "", NewScriptCreationError(jobSpec.Name, outputDir, err)
		}
	}

	// Set log path based on job name; only override if caller requests it or script has no output set
	// Capture before override: separate output when stderr is explicitly set to a different path
	arraySeparateOutput := jobSpec.Array != nil && specs.Control.Stderr != "" && specs.Control.Stderr != specs.Control.Stdout
	if jobSpec.Array != nil {
		// Array job: silence scheduler output; exec redirect in script body handles per-task logs
		specs.Control.Stdout = "/dev/null"
		specs.Control.Stderr = "/dev/null"
	} else if jobSpec.Name != "" && (jobSpec.OverrideOutput || specs.Control.Stdout == "") {
		specs.Control.Stdout = filepath.Join(outputDir, fmt.Sprintf("%s.log", safeJobName(jobSpec.Name)))
	}
	if specs.Control.Stderr == "" && specs.Control.Stdout != "" {
		specs.Control.Stderr = specs.Control.Stdout
	}

	// Generate script filename
	scriptName := "job.pbs"
	if jobSpec.Name != "" {
		scriptName = fmt.Sprintf("%s.pbs", safeJobName(jobSpec.Name))
	}

	scriptPath := filepath.Join(outputDir, scriptName)

	// Create the batch script
	file, err := createScriptFile(scriptPath, jobSpec.UniqueName)
	if err != nil {
		return "", NewScriptCreationError(jobSpec.Name, scriptPath, err)
	}
	defer file.Close()

	writer := bufio.NewWriter(file)
	defer writer.Flush()

	// Write shebang
	fmt.Fprintln(writer, "#!/bin/bash")

	// Write the directives not consumed by Spec or Control
	for _, flag := range specs.RemainingFlags {
		fmt.Fprintf(writer, "#PBS %s\n", flag)
	}
	// The job gets the whole submit environment. A script's own -v only adds.
	if !slices.Contains(specs.RemainingFlags, "-V") {
		fmt.Fprintln(writer, "#PBS -V")
	}

	// Write RuntimeConfig directives
	ctrl := specs.Control
	if ctrl.JobName != "" {
		// PBS may limit job names to 15 characters; truncate if necessary to avoid qsub rejections.
		jobName := ctrl.JobName
		if len(jobName) > 15 {
			jobName = jobName[:15]
		}
		fmt.Fprintf(writer, "#PBS -N %s\n", jobName)
	}
	// One file for both streams is -j oe. Two -o and -e of one path make the later copy replace the earlier.
	mergeOutput := ctrl.Stdout != "" && ctrl.AbsStdout() == ctrl.AbsStderr()
	if ctrl.Stdout != "" {
		fmt.Fprintf(writer, "#PBS -o %s\n", directivePath(ctrl.AbsStdout()))
	}
	if mergeOutput {
		fmt.Fprintln(writer, "#PBS -j oe")
	} else if ctrl.Stderr != "" {
		fmt.Fprintf(writer, "#PBS -e %s\n", directivePath(ctrl.AbsStderr()))
	}
	if ctrl.Partition != "" {
		fmt.Fprintf(writer, "#PBS -q %s\n", ctrl.Partition)
	}
	if ctrl.Account != "" {
		fmt.Fprintf(writer, "#PBS -A %s\n", ctrl.Account)
	}

	// Write ResourceSpec directives (only when the resources parsed)
	if specs.Spec != nil {
		rs := specs.Spec

		// Generate select= directive when node count or task distribution is specified.
		// Multi-chunk (when Ntasks % Nodes != 0) is handled below at line 541.
		if rs.TasksPerNode > 0 || rs.Nodes > 0 {
			nodes := rs.Nodes
			if nodes <= 0 {
				// Nodes unspecified: safe to default to 1 for single-rank jobs.
				// Multi-rank jobs need an explicit node count to distribute correctly.
				if rs.IsMPI() {
					return "", fmt.Errorf("PBS needs a node count when ranks per node is set (%d ranks, no nodes)", rs.GetNtasks())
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
					return "", fmt.Errorf("PBS GPU jobs need the same ranks on every node (%d ranks over %d nodes)", rs.Ntasks, nodes)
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
				fmt.Fprintf(writer, "#PBS -l select=%s\n", chunks)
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
				fmt.Fprintf(writer, "#PBS -l %s\n", strings.Join(selectParts, ":"))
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
						return "", fmt.Errorf("PBS GPU jobs need a node count (%d ranks, no nodes)", ranks)
					}
					cpuPerTask := max(rs.CpusPerTask, 1)
					fmt.Fprintf(writer, "#PBS -l select=%s\n", pbsSelectChunkBody(ranks, cpuPerTask, 1, rs.GetMemPerTaskMB(), rs.SelectExtra))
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
					fmt.Fprintf(writer, "#PBS -l %s\n", strings.Join(selectParts, ":"))
				}
			}
		}

		if rs.Time > 0 {
			fmt.Fprintf(writer, "#PBS -l walltime=%s\n", units.FormatHMS(rs.Time))
		}
		hasPlace := slices.ContainsFunc(specs.RemainingFlags, func(flag string) bool {
			return strings.HasPrefix(flag, "-l ") && strings.Contains(flag, "place=")
		})
		if rs.Exclusive && !hasPlace {
			fmt.Fprintln(writer, "#PBS -l place=excl")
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
		fmt.Fprintf(writer, "#PBS -m %s\n", mailOpts)
	}
	if ctrl.MailUser != "" {
		fmt.Fprintf(writer, "#PBS -M %s\n", ctrl.MailUser)
	}

	// Array directive
	if jobSpec.Array != nil {
		arr := jobSpec.Array
		r := fmt.Sprintf("1-%d", arr.Count)
		if arr.Limit > 0 {
			r += fmt.Sprintf("%%%d", arr.Limit)
		}
		fmt.Fprintf(writer, "#PBS -J %s\n", r)
	}

	fmt.Fprintln(writer, "")

	// PBS has no directive for the working directory, and a job starts in the home directory.
	if specs.Control.WorkDir != "" {
		fmt.Fprintf(writer, "cd %s || exit 1\n\n", utils.ShellQuote(specs.Control.WorkDir))
	}

	if specs.Spec != nil {
		writeResourceExports(writer, specs.Spec, jobenv.PBS.Job)
	}
	writeLoginNodeExport(writer)

	// Array job: extract input line, set ARRAY_ARGS, and redirect output
	var arrayRows map[string]string
	if jobSpec.Array != nil {
		writeArrayBlock(writer, "$PBS_ARRAY_INDEX",
			jobSpec.Array.InputFile, outputDir, safeJobName(jobSpec.Name),
			jobSpec.Array.Count, arraySeparateOutput)
		arrayRows = map[string]string{
			"Array Job ID": "$PBS_JOBID",
			"Array Index":  "$PBS_ARRAY_INDEX",
			"Array File":   arrayFileRef,
			"Array Args":   "$ARRAY_ARGS",
		}
	}

	// Print job information at start
	writeJobHeader(writer, "$PBS_JOBID", specs, units.FormatTimeDetail, jobSpec.Metadata, arrayRows)
	fmt.Fprintln(writer, "")

	// Write the command and capture exit code
	fmt.Fprintln(writer, jobSpec.Command)
	fmt.Fprintln(writer, "_EXIT_CODE=$?")

	// Print completion info
	fmt.Fprintln(writer, "")
	writeJobFooter(writer, "$PBS_JOBID")

	// Self-delete the script after execution (unless in debug mode or KeepScript)
	if !utils.DebugMode && !jobSpec.KeepScript {
		fmt.Fprintf(writer, "rm -f %s\n", utils.ShellWord(scriptPath))
	}

	// Exit with command's exit code
	fmt.Fprintln(writer, "exit $_EXIT_CODE")

	// Make executable
	if err := utils.MakeExecutable(scriptPath); err != nil {
		return "", NewScriptCreationError(jobSpec.Name, scriptPath, err)
	}

	return scriptPath, nil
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

func (p *PbsScheduler) Submit(ctx context.Context, scriptPath string, deps []Dependency) (string, error) {
	if err := CheckDependencies(SchedulerPBS, deps); err != nil {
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
		return "", NewSubmissionError("PBS", filepath.Base(scriptPath), string(output), err)
	}

	jobID := strings.TrimSpace(pbsJobIDRe.FindString(string(output)))
	if jobID == "" {
		return "", fmt.Errorf("%w: %s", ErrJobIDParseFailed, string(output))
	}

	return jobID, nil
}

// GetClusterInfo retrieves cluster configuration (GPUs, limits)
// Returns nil if information is not available
func (p *PbsScheduler) GetClusterInfo(ctx context.Context) (*ClusterInfo, error) {
	if p.cachedClusterInfo != nil {
		return p.cachedClusterInfo, nil
	}

	info := &ClusterInfo{
		AvailableGpus: make([]GpuInfo, 0),
		Limits:        make([]ResourceLimits, 0),
	}

	// Single pbsnodes call: CPU/mem per queue, GPU info.
	var nodeInfo map[string]ResourceLimits
	if p.pbsnodesBin != "" {
		ni, gpus, err := p.getNodeInfoByQueue()
		if err == nil {
			nodeInfo = ni
			info.AvailableGpus = gpus
			for _, r := range ni {
				if r.MaxCpusPerNode > info.MaxCpusPerNode {
					info.MaxCpusPerNode = r.MaxCpusPerNode
				}
				if r.MaxMemMBPerNode > info.MaxMemMBPerNode {
					info.MaxMemMBPerNode = r.MaxMemMBPerNode
				}
			}
		}
	}

	// Get queue limits
	if p.qstatBin != "" {
		limits, err := p.getQueueLimits(nodeInfo, info.AvailableGpus)
		if err == nil {
			info.Limits = limits
		}
	}

	if info.MaxCpusPerNode == 0 && info.MaxMemMBPerNode == 0 && len(info.AvailableGpus) == 0 {
		return nil, ErrClusterInfoUnavailable
	}

	p.cachedClusterInfo = info
	return info, nil
}

// getNodeInfoByQueue queries PBS for node CPU/mem and GPU info in a single pbsnodes -a call.
// Returns per-queue max CPU/mem and a GPU list.
func (p *PbsScheduler) getNodeInfoByQueue() (map[string]ResourceLimits, []GpuInfo, error) {
	output, err := runCommand(context.Background(), "PBS", "query-node-info", p.pbsnodesBin, "-a")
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
		if nodeQueue != "" && active {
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
// nodeInfo (from getNodeInfoByQueue) provides actual node CPU/mem maxima per queue.
func (p *PbsScheduler) getQueueLimits(nodeInfo map[string]ResourceLimits, gpuInfo []GpuInfo) ([]ResourceLimits, error) {
	output, err := runCommand(context.Background(), "PBS", "query-queues", p.qstatBin, "-Qf")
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

	// Merge actual node CPU/mem into queue limits
	if nodeInfo != nil {
		for queueName, limit := range queueLimits {
			if node, ok := nodeInfo[queueName]; ok {
				if node.MaxCpusPerNode > 0 {
					limit.MaxCpusPerNode = node.MaxCpusPerNode
				}
				if node.MaxMemMBPerNode > 0 {
					limit.MaxMemMBPerNode = node.MaxMemMBPerNode
				}
				queueLimits[queueName] = limit
			}
		}
	}

	// Convert map to slice
	limits := make([]ResourceLimits, 0, len(queueLimits))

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

// GetJobResources reads allocated resources from PBS environment variables.
//   - Fields with value 0 were not exposed by PBS.
//   - PBS sets no variable with the job's memory, so MemPerNodeMB is never set.
//   - The ranks and nodes are counted in the file PBS_NODEFILE names, which has mpiprocs lines per chunk. PBS sets no variable with either count.
//   - https://github.com/openpbs/openpbs/blob/master/doc/man1/pbs_resources.7B
func (s *PbsScheduler) GetJobResources() *ResourceSpec {
	if _, ok := os.LookupEnv(jobenv.PBS.Job); !ok {
		return nil
	}
	res := &ResourceSpec{}
	_, res.Nodes = pbsNodeFile()
	// NCPUS is the first select chunk's ompthreads, else its ncpus, which counts every rank on the node.
	// It is the CPUs of one rank for a job with one rank per chunk, such as an interactive allocation, or one that sets ompthreads.
	// A script CondaTainer generated exports the CPUs of one rank as NCPU, which CurrentJobResources reads first.
	// https://help.altair.com/2024.1.0/PBS%20Professional/PBSUserGuide2024.1.pdf#page=119
	if v := getEnvInt("NCPUS"); v != nil {
		res.CpusPerTask = *v
	}

	res.Ntasks = jobRankCount()
	if n := jobGpuCount(); n != nil && *n > 0 {
		res.Gpu = &GpuSpec{Count: *n}
	}
	return res
}

// pbsNodeFile returns the ranks and the distinct nodes listed in the file PBS_NODEFILE names, or 0, 0 when it is unset or unreadable.
func pbsNodeFile() (ranks, nodes int) {
	path := os.Getenv("PBS_NODEFILE")
	if path == "" {
		return 0, 0
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, 0
	}
	seen := map[string]bool{}
	for _, host := range strings.Fields(string(data)) {
		ranks++
		seen[host] = true
	}
	return ranks, len(seen)
}

// States asks qstat for the state of each job. A failed qstat is an error, a job it does not know included.
func (p *PbsScheduler) States(ctx context.Context, ids []string) (map[string]JobState, error) {
	if p.qstatBin == "" {
		return nil, NewClusterError("PBS", "job status", fmt.Errorf("qstat not found"))
	}
	return statesEach(ids, func(id string) (JobState, error) {
		out, err := runCommand(ctx, "PBS", "job-status", p.qstatBin, "-f", id)
		if err != nil {
			return JobUnknown, NewClusterError("PBS", "job status", withOutput(err, out))
		}
		return pbsJobState(string(out)), nil
	})
}

// pbsJobState reads job_state from qstat -f. A finished job succeeded when its Exit_status is 0.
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
	case "R", "E":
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
func (p *PbsScheduler) Cancel(ctx context.Context, ids []string) ([]CancelResult, error) {
	qdelBin := siblingBin(p.qsubBin, "qdel")
	if qdelBin == "" {
		return nil, NewClusterError("PBS", "cancel jobs", fmt.Errorf("qdel not found"))
	}
	return cancelEach(ctx, "PBS", qdelBin, ids)
}

// newPbsParser returns a scheduler that only reads directives, with no scheduler installed.
func newPbsParser() *PbsScheduler {
	return &PbsScheduler{directiveRe: regexp.MustCompile(`^\s*#PBS\s+(.+)$`)}
}
