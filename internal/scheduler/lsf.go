package scheduler

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// LsfScheduler implements the Scheduler interface for IBM Spectrum LSF
// EXPERIMENTAL: LSF is not tested on real clusters and may have edge cases. Feedback welcome.
type LsfScheduler struct {
	bsubBin           string
	bjobsBin          string
	lshostsBin        string
	bqueuesBin        string
	directiveRe       *regexp.Regexp
	jobIDRe           *regexp.Regexp
	cachedClusterInfo *ClusterInfo
}

// NewLsfScheduler runs LSF through its commands, from the absolute path of bsub.
func NewLsfScheduler(binPath string) *LsfScheduler {
	bjobsCmd := siblingBin(binPath, "bjobs")
	lshostsCmd := siblingBin(binPath, "lshosts")
	bqueuesCmd := siblingBin(binPath, "bqueues")

	return &LsfScheduler{
		bsubBin:     binPath,
		bjobsBin:    bjobsCmd,
		lshostsBin:  lshostsCmd,
		bqueuesBin:  bqueuesCmd,
		directiveRe: regexp.MustCompile(`^\s*#BSUB\s+(.+)$`),
		jobIDRe:     regexp.MustCompile(`Job <(\d+)> is submitted`),
	}
}

// JobIDVar returns the name of the LSF job ID environment variable.
func (l *LsfScheduler) JobIDVar() string { return jobenv.LSF.JobID }

// GetCurrentJobID returns the LSF job ID of the currently running job, or "".
func (l *LsfScheduler) GetCurrentJobID() string { return os.Getenv(l.JobIDVar()) }
func (l *LsfScheduler) JobIDEnvExpr() string    { return "${" + l.JobIDVar() + "}" }

// NodeNameEnvExpr is the first host in the job's host list.
func (l *LsfScheduler) NodeNameEnvExpr() string { return "${LSB_HOSTS%% *}" }

// TmpDirVar returns the name of the LSF per-job node-local tmpdir env var.
func (l *LsfScheduler) TmpDirVar() string { return jobenv.LSF.TmpDir }

// GetTmpDir returns the LSF node-local tmp directory for the current job, or "".
func (l *LsfScheduler) GetTmpDir() string { return os.Getenv(l.TmpDirVar()) }

// JobExecCommand is unsupported: LSF has no command that runs a process in an existing job from outside it.
func (l *LsfScheduler) JobExecCommand(string) ([]string, error) { return nil, ErrExecUnsupported }

// IsAvailable checks if the LSF binary is present on this system.
func (l *LsfScheduler) IsAvailable() bool {
	return l.bsubBin != ""
}

// IsInsideJob returns true if the current process is running inside an LSF job.
func (l *LsfScheduler) IsInsideJob() bool {
	_, ok := os.LookupEnv(jobenv.LSF.Job)
	return ok
}

func (l *LsfScheduler) GetType() SchedulerType { return SchedulerLSF }
func (l *LsfScheduler) GetBinary() string      { return l.bsubBin }

// GetVersion returns the LSF version string, or "" on failure.
func (l *LsfScheduler) GetVersion(ctx context.Context) string {
	if l.bsubBin == "" {
		return ""
	}
	version, err := l.getLsfVersion(ctx)
	if err != nil {
		return ""
	}
	return version
}

// getLsfVersion attempts to get the LSF version
func (l *LsfScheduler) getLsfVersion(ctx context.Context) (string, error) {
	output, err := runCommand(ctx, "LSF", "get-version", l.bsubBin, "-V")
	if err != nil {
		return "", err
	}

	// Parse version from output like "IBM Spectrum LSF 10.1.0.0, ..."
	versionStr := strings.TrimSpace(string(output))
	return versionStr, nil
}

// ReadScriptSpecs parses #BSUB directives from a build script using the shared pipeline.
func (l *LsfScheduler) ReadScriptSpecs(scriptPath string) (*ScriptSpecs, error) {
	lines, err := readFileLines(scriptPath)
	if err != nil {
		return nil, err
	}
	return l.readLines(scriptPath, lines)
}

// readLines is ReadScriptSpecs on the lines of a script.
func (l *LsfScheduler) readLines(scriptPath string, lines []string) (*ScriptSpecs, error) {
	lines = headerLines(scriptPath, lines, l.extractDirectives)
	return parseScript(scriptPath, lines, l.extractDirectives, l.parseRuntimeConfig, l.parseResourceSpec)
}

// lsfAttached is a short bsub option with a number joined to it. LSF has options of several letters, so a letter after one is never split off.
var lsfAttached = regexp.MustCompile(`^-[nWM][0-9]`)

// extractDirectives returns the options of the #BSUB lines, one each.
func (l *LsfScheduler) extractDirectives(lines []string) []string {
	directives := make([]string, 0)
	for _, line := range lines {
		if matches := l.directiveRe.FindStringSubmatch(line); matches != nil {
			directives = append(directives, splitDirective(stripInlineComment(matches[1]), lsfAttached)...)
		}
	}
	return directives
}

// parseRuntimeConfig consumes job control fields from the directive list.
// Returns unconsumed directives for parseResourceSpec.
func (l *LsfScheduler) parseRuntimeConfig(directives []string) (RuntimeConfig, []string, error) {
	rc := RuntimeConfig{}
	remaining := make([]string, 0)
	for _, flag := range directives {
		recognized := true
		switch {
		case flagMatches(flag, "-J"):
			rc.JobName, _ = flagValue(flag, "-J")
		case flagMatches(flag, "-cwd"):
			v, _ := flagValue(flag, "-cwd")
			rc.WorkDir = absPath(unquotePath(v))
		case flagMatches(flag, "-o"):
			v, _ := flagValue(flag, "-o")
			rc.Stdout = unquotePath(v)
		case flagMatches(flag, "-e"):
			v, _ := flagValue(flag, "-e")
			rc.Stderr = unquotePath(v)
		case flag == "-B":
			rc.EmailOnBegin = true
		case flag == "-N":
			rc.EmailOnEnd = true
		case flagMatches(flag, "-u"):
			rc.MailUser, _ = flagValue(flag, "-u")
		case flagMatches(flag, "-q"):
			rc.Partition, _ = flagValue(flag, "-q")
		case flagMatches(flag, "-P"):
			rc.Account, _ = flagValue(flag, "-P")
		default:
			recognized = false
		}
		if !recognized {
			remaining = append(remaining, flag)
		}
	}
	return rc, remaining, nil
}

// lsfSpanInfo accumulates span[...], affinity[cores(...)] and per-slot memory info from -R.
type lsfSpanInfo struct {
	singleNode      bool  // span[hosts=1]
	ptile           int   // span[ptile=M], 0 = not set
	cores           int   // affinity[cores(T)], 0 = not set
	rawMemPerSlotMB int64 // rusage[mem=X] converted to MB, 0 = not set
}

// lsfAffinityRe matches affinity[cores(N)] in an LSF -R resource string.
var lsfAffinityRe = regexp.MustCompile(`affinity\[cores\((\d+)\)\]`)

// parseResourceSpec consumes resource fields from the directive list using a two-pass
// approach so that -n semantics can be resolved after all -R span/affinity info is known.
// Returns nil, all directives and the reason on any parse failure (unparsed).
func (l *LsfScheduler) parseResourceSpec(directives []string) (*ResourceSpec, []string, error) {
	defaults := GetSpecDefaults()
	rs := &ResourceSpec{
		CpusPerTask:  defaults.CpusPerTask,
		TasksPerNode: defaults.TasksPerNode,
		Nodes:        defaults.Nodes,
		MemPerNodeMB: defaults.MemPerNodeMB,
		Time:         defaults.Time,
	}
	remaining := make([]string, 0)

	// Pass 1: collect all directives; defer -n interpretation until span context is known.
	var rawN int
	var hasN bool
	var span lsfSpanInfo

	for _, flag := range directives {
		recognized := true
		var parseErr error

		switch {
		case flagMatches(flag, "-n"):
			_, parseErr = flagScanInt(flag, &rawN, "-n")
			hasN = true
		case flagMatches(flag, "-W"):
			_, parseErr = flagScan(flag, &rs.Time, parseLsfRunLimit, "-W")
		case flagMatches(flag, "-gpu"):
			gpuStr, _ := flagValue(flag, "-gpu")
			gpuStr = strings.Trim(gpuStr, "\"'")
			if gpu := parseLsfGpuDirective(gpuStr); gpu != nil {
				rs.Gpu = gpu
			}
		case flagMatches(flag, "-R"):
			resStr, _ := flagValue(flag, "-R")
			resStr = strings.Trim(resStr, "\"'")
			parseErr = l.parseLsfResourceIntoSpec(resStr, rs, &span)
			switch rest := lsfOtherRequirements(resStr); rest {
			case "":
			case resStr:
				recognized = false
			default:
				quote := `"`
				if strings.Contains(rest, quote) {
					quote = "'"
				}
				remaining = append(remaining, "-R "+quote+rest+quote)
			}
		case flag == "-x":
			rs.Exclusive = true
		default:
			recognized = false
		}

		if parseErr != nil {
			return nil, directives, directiveError(flag, parseErr)
		}
		if !recognized {
			remaining = append(remaining, flag)
		}
	}

	// Pass 2: resolve -n meaning based on span context, then resolve per-slot memory.
	if hasN {
		switch {
		case span.singleNode:
			rs.Nodes = 1
			if span.cores > 0 {
				// Hybrid single-node: -n is number of processes; affinity[cores(T)] is CPUs per process.
				// slot = one process = T cores; -n M → M processes × T cores on one node.
				rs.Ntasks = rawN
				rs.TasksPerNode = rawN
				rs.CpusPerTask = span.cores
			} else {
				// OpenMP single-node: slot = one core; -n N means N CPU slots (cores).
				// 1 process uses all N cores; rusage[mem=X] is X per core (per slot).
				rs.Ntasks = 1
				rs.TasksPerNode = 1
				rs.CpusPerTask = rawN
			}
		case span.ptile > 0:
			// MPI (±OpenMP): -n is total tasks; ptile is tasks per node.
			// Use ceiling division to calculate nodes when not evenly divisible.
			rs.Ntasks = rawN
			rs.TasksPerNode = span.ptile
			rs.Nodes = (rawN + span.ptile - 1) / span.ptile // ceiling division
			if span.cores > 0 {
				rs.CpusPerTask = span.cores // MPI+OpenMP: affinity sets thread count
			} else {
				rs.CpusPerTask = 1 // pure MPI: single-threaded tasks
			}
		default:
			// No span: -n is total tasks, free distribution (no ptile constraint).
			// Nodes=0 and TasksPerNode=0 signal "unspecified" — generation omits span.
			// affinity[cores(T)] without ptile → hybrid free-dist; otherwise pure MPI.
			rs.Nodes = 0
			rs.Ntasks = rawN
			rs.TasksPerNode = 0
			if span.cores > 0 {
				rs.CpusPerTask = span.cores // affinity[cores(T)] without ptile → hybrid
			} else {
				rs.CpusPerTask = 1 // pure MPI
			}
		}
	}
	// Resolve memory: both rusage[mem=X] and -M are per-slot (per-task in LSF).
	// Resolve rusage[mem=X]: per-slot memory reservation (MB, per LSF docs).
	// Slot semantics depend on affinity:
	//   span[hosts=1] no affinity : slot = 1 core  → MemPerCpuMB = X
	//   span[hosts=1] affinity[T] : slot = T cores → MemPerCpuMB = X/T
	//   span[ptile=M]             : slot = 1 task  → MemPerCpuMB = X/1 (pure MPI)
	//                                                MemPerCpuMB = X/T (hybrid, affinity[T])
	//   no span (free-dist)       : slot = 1 task  → same as ptile
	// When -n is absent: treat memory value as per-node directly.
	cpt := span.cores
	if cpt <= 0 {
		cpt = 1
	}
	if hasN {
		if span.rawMemPerSlotMB > 0 {
			rs.MemPerCpuMB = span.rawMemPerSlotMB / int64(cpt)
			rs.MemPerNodeMB = 0 // clear default so GetMemPerNodeMB() derives correctly
		}
	} else {
		// No -n: can't determine slot count; treat memory value as per-node directly.
		if span.rawMemPerSlotMB > 0 {
			rs.MemPerNodeMB = span.rawMemPerSlotMB
		}
	}

	return rs, remaining, nil
}

// lsfModelled are the parts of an -R string that parseLsfResourceIntoSpec reads.
var lsfModelled = regexp.MustCompile(`(span|rusage)\[[^\]]*\]|affinity\[cores\(\d+\)\]`)

// lsfOtherRequirements is what an -R string asks for beside the parts the spec holds, such as select[...] or order[...].
//   - A rusage keeps its other resources. How long the memory is reserved belongs to the memory and is left out.
func lsfOtherRequirements(res string) string {
	rest := lsfModelled.ReplaceAllStringFunc(res, func(part string) string {
		body, ok := strings.CutPrefix(part, "rusage[")
		if !ok {
			return " "
		}
		var other []string
		for _, pair := range strings.FieldsFunc(strings.TrimSuffix(body, "]"), func(r rune) bool { return r == ':' || r == ',' }) {
			key, _, _ := strings.Cut(strings.TrimSpace(pair), "=")
			switch strings.TrimSpace(key) {
			case "mem", "ngpus", "ngpus_physical", "duration", "decay":
			default:
				other = append(other, strings.TrimSpace(pair))
			}
		}
		if len(other) == 0 {
			return " "
		}
		return "rusage[" + strings.Join(other, ",") + "]"
	})
	if rest == res {
		return res
	}
	return strings.Join(strings.Fields(rest), " ")
}

// lsfGpuOptions is the options of a -gpu value beside the count and the type, each after a ":", such as ":mode=shared".
func lsfGpuOptions(gpu *GpuSpec) string {
	var b strings.Builder
	for _, part := range strings.Split(gpu.Raw, ":") {
		switch key, _, ok := strings.Cut(part, "="); strings.TrimSpace(key) {
		case "num", "type", "gmodel", "ngpus", "ngpus_physical":
		default:
			if ok {
				fmt.Fprintf(&b, ":%s", strings.TrimSpace(part))
			}
		}
	}
	return b.String()
}

// parseLsfResourceIntoSpec parses LSF -R resource requirement strings into a ResourceSpec and accumulates span/affinity info in span.
//   - Supports: rusage[mem=N], rusage[ngpus_physical=N], span[hosts=1], span[ptile=M], affinity[cores(T)].
//   - Returns an error if a known key has an invalid value.
func (l *LsfScheduler) parseLsfResourceIntoSpec(resStr string, rs *ResourceSpec, span *lsfSpanInfo) error {
	// Look for span[...] block
	spanIdx := strings.Index(resStr, "span[")
	if spanIdx >= 0 {
		start := spanIdx + len("span[")
		end := strings.Index(resStr[start:], "]")
		if end >= 0 {
			spanContent := resStr[start : start+end]
			pairs := strings.FieldsFunc(spanContent, func(r rune) bool {
				return r == ':' || r == ','
			})
			for _, pair := range pairs {
				kv := strings.SplitN(pair, "=", 2)
				if len(kv) != 2 {
					continue
				}
				key := strings.TrimSpace(kv[0])
				value := strings.TrimSpace(kv[1])
				switch key {
				case "hosts":
					n, err := strconv.Atoi(value)
					if err != nil {
						return fmt.Errorf("invalid span[hosts=] value %q: %w", value, err)
					}
					if n == 1 {
						span.singleNode = true
					} else {
						logParseWarning("LSF: span[hosts=%d] > 1 is not supported; ignoring (use span[ptile=M] for multi-node)", n)
					}
				case "ptile":
					n, err := strconv.Atoi(value)
					if err != nil {
						return fmt.Errorf("invalid span[ptile=] value %q: %w", value, err)
					}
					span.ptile = n
				}
			}
		}
	}

	// Look for affinity[cores(N)] block
	if m := lsfAffinityRe.FindStringSubmatch(resStr); m != nil {
		n, err := strconv.Atoi(m[1])
		if err == nil {
			span.cores = n
		}
	}

	// Look for rusage[...] block
	rusageIdx := strings.Index(resStr, "rusage[")
	if rusageIdx < 0 {
		return nil
	}

	// Extract content between brackets
	start := rusageIdx + len("rusage[")
	end := strings.Index(resStr[start:], "]")
	if end < 0 {
		return nil
	}

	rusageContent := resStr[start : start+end]

	// Parse key=value pairs separated by colons or commas
	pairs := strings.FieldsFunc(rusageContent, func(r rune) bool {
		return r == ':' || r == ','
	})

	for _, pair := range pairs {
		kv := strings.SplitN(pair, "=", 2)
		if len(kv) != 2 {
			continue
		}

		key := strings.TrimSpace(kv[0])
		value := strings.TrimSpace(kv[1])

		switch key {
		case "mem":
			// rusage[mem=N] defaults to MB per LSF docs; LSF_UNIT_FOR_LIMITS overrides.
			mem, err := parseLsfMemoryWithUnits(value)
			if err != nil {
				return fmt.Errorf("invalid rusage[mem=] value %q: %w", value, err)
			}
			span.rawMemPerSlotMB = mem // per-slot; resolved to per-cpu in Pass 2
		case "ngpus_physical", "ngpus":
			count, err := strconv.Atoi(value)
			if err != nil {
				return fmt.Errorf("invalid rusage[%s=] value %q: %w", key, value, err)
			}
			rs.Gpu = &GpuSpec{
				Type:  "gpu",
				Count: count,
				Raw:   fmt.Sprintf("%s=%s", key, value),
			}
		}
	}
	return nil
}

// parseLsfGpuDirective parses LSF -gpu directive content
// Format: num=N[:type=T[:...]]
func parseLsfGpuDirective(gpuStr string) *GpuSpec {
	if gpuStr == "" {
		return nil
	}

	spec := &GpuSpec{
		Raw:   gpuStr,
		Count: 1,
		Type:  "gpu",
	}

	// Parse key=value pairs separated by colons
	parts := strings.Split(gpuStr, ":")
	for _, part := range parts {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}

		key := strings.TrimSpace(kv[0])
		value := strings.TrimSpace(kv[1])

		switch key {
		case "num":
			if count, err := strconv.Atoi(value); err == nil {
				spec.Count = count
			}
		case "type", "gmodel":
			spec.Type = value
		}
	}

	return spec
}

// lsfFullEnv returns flags with a -env directive that limits the job's
// environment replaced by one that copies everything, keeping its assignments.
// With no -env directive LSF copies the environment itself, so none is added.
func lsfFullEnv(flags []string) []string {
	rest, value, found := takeFlag(flags, "-env")
	if !found {
		return flags
	}
	full, limited := fullEnvValue(value, "all", ", ")
	env := `-env "` + full + `"`
	if limited {
		noteEnvOverride("Your script sets -env "+value, env)
	}
	return append(rest, env)
}

// CreateScriptWithSpec generates an LSF batch script
func (l *LsfScheduler) CreateScriptWithSpec(jobSpec *JobSpec, outputDir string) (string, error) {
	specs := jobSpec.Specs

	// No TasksPerNode normalization: TasksPerNode=0 means "freely distributed" and
	// routes to the no-span MPI path in generation. span[ptile=0] is never emitted.

	if err := checkJobLines(jobSpec, outputDir); err != nil {
		return "", err
	}

	// Create output directory if specified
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
	scriptName := "job.lsf"
	if jobSpec.Name != "" {
		scriptName = fmt.Sprintf("%s.lsf", safeJobName(jobSpec.Name))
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

	// Write unrecognized flags (RemainingFlags only contains flags not parsed into typed fields).
	// Skip any -M flags when enforcement is active: a computed -M will be emitted in the
	// resource section below, so preserving the original would produce a duplicate.
	skipExistingM := specs.Spec != nil && lsfMemoryEnforcement() != lsfMemEnforcementNone
	// A script's own -m is a host list that cannot be merged with an excluded-node list, so
	// the job's list replaces it and scheduler.exclude_nodes yields to it.
	scriptHasHosts := false
	for _, flag := range specs.RemainingFlags {
		scriptHasHosts = scriptHasHosts || flagMatches(flag, "-m")
	}
	excluded := specs.Control.ExcludedNodes()
	if specs.Control.ExcludeNodes == nil && scriptHasHosts {
		excluded = nil
	}
	for _, flag := range lsfFullEnv(specs.RemainingFlags) {
		if skipExistingM && flagMatches(flag, "-M") {
			continue
		}
		if len(excluded) > 0 && flagMatches(flag, "-m") {
			continue
		}
		fmt.Fprintf(writer, "#BSUB %s\n", flag)
	}

	// Add job name if specified; for array jobs embed the range inside the name
	if specs.Control.JobName != "" {
		if jobSpec.Array != nil {
			arr := jobSpec.Array
			r := fmt.Sprintf("[1-%d", arr.Count)
			if arr.Limit > 0 {
				r += fmt.Sprintf("%%%d", arr.Limit)
			}
			fmt.Fprintf(writer, "#BSUB -J \"%s%s]\"\n", specs.Control.JobName, r)
		} else {
			fmt.Fprintf(writer, "#BSUB -J %s\n", specs.Control.JobName)
		}
	}

	// Add custom stdout if specified
	if specs.Control.WorkDir != "" {
		fmt.Fprintf(writer, "#BSUB -cwd %s\n", directivePath(specs.Control.WorkDir))
	}
	if specs.Control.Stdout != "" {
		fmt.Fprintf(writer, "#BSUB -o %s\n", directivePath(specs.Control.AbsStdout()))
	}
	if specs.Control.Stderr != "" {
		fmt.Fprintf(writer, "#BSUB -e %s\n", directivePath(specs.Control.AbsStderr()))
	}

	// Add email notifications if specified
	if specs.Control.EmailOnBegin {
		fmt.Fprintln(writer, "#BSUB -B")
	}
	if specs.Control.EmailOnEnd {
		fmt.Fprintln(writer, "#BSUB -N")
	}
	if specs.Control.MailUser != "" {
		fmt.Fprintf(writer, "#BSUB -u %s\n", specs.Control.MailUser)
	}
	if specs.Control.Partition != "" {
		fmt.Fprintf(writer, "#BSUB -q %s\n", specs.Control.Partition)
	}
	if specs.Control.Account != "" {
		fmt.Fprintf(writer, "#BSUB -P %s\n", specs.Control.Account)
	}
	if len(excluded) > 0 {
		fmt.Fprintf(writer, "#BSUB -m \"all ~%s\"\n", strings.Join(excluded, " ~"))
	}

	// Resource directives — only when Spec is available
	if specs.Spec != nil {
		rs := specs.Spec

		// rusage[mem=X] is the per-slot memory allocation request in LSF.
		// Ceiling-divide per-node MB by slotsPerNode to get per-slot MB.
		// MPI jobs: slot = one rank (slotsPerNode = TasksPerNode).
		// OpenMP / single-node / no-span: slot = one CPU (slotsPerNode = CpusPerTask).
		// isMPI = GetNtasks() > 1 (uses Ntasks if set, else Nodes×TasksPerNode, min 1).
		// Three generation paths:
		//   !isMPI                     → OpenMP: span[hosts=1]
		//   isMPI && TasksPerNode > 0  → MPI/Hybrid with known ptile: span[ptile=M]
		//   isMPI && TasksPerNode == 0 → free distribution: no span, just -n Ntasks
		isMPI := rs.IsMPI()
		// Calculate TasksPerNode when both Nodes and Ntasks are set but TasksPerNode is not
		tasksPerNode := rs.TasksPerNode
		if tasksPerNode == 0 && rs.Nodes > 0 && rs.GetNtasks() > 0 {
			// Use ceiling to ensure all tasks fit
			tasksPerNode = (rs.GetNtasks() + rs.Nodes - 1) / rs.Nodes
		}

		// Compute per-slot memory (MB) for rusage[mem=] and -M.
		// rusage_mem (per-slot) = MemPerCpuMB × affinity_cores.
		// Hybrid uses affinity[cores(CpusPerTask)]; all other cases affinity_cores = 1.
		var memPerSlotMB int64
		if rs.MemPerCpuMB > 0 {
			cpuPerSlot := 1
			if isMPI && rs.CpusPerTask > 1 {
				cpuPerSlot = rs.CpusPerTask
			}
			memPerSlotMB = rs.MemPerCpuMB * int64(cpuPerSlot)
		} else if rs.MemPerNodeMB > 0 {
			// Per-node → per-slot: divide by slotsPerNode.
			// Use calculated tasksPerNode if available; otherwise fall back to slotsPerNode=1.
			slotsPerNode := 1
			if isMPI {
				if tasksPerNode > 0 {
					slotsPerNode = tasksPerNode
				}
			} else {
				if rs.CpusPerTask > 0 {
					slotsPerNode = rs.CpusPerTask
				}
			}
			memPerSlotMB = (rs.MemPerNodeMB + int64(slotsPerNode) - 1) / int64(slotsPerNode)
		}
		memStr := ""
		if memPerSlotMB > 0 {
			memStr = fmt.Sprintf(" rusage[mem=%dMB]", memPerSlotMB)
		}

		switch {
		case !isMPI:
			// OpenMP / single-node: -n = total CPUs; span[hosts=1]
			if rs.CpusPerTask > 0 {
				fmt.Fprintf(writer, "#BSUB -n %d\n", rs.CpusPerTask)
			}
			fmt.Fprintf(writer, "#BSUB -R \"span[hosts=1]%s\"\n", memStr)
		case tasksPerNode > 0:
			// MPI/Hybrid with known tasks-per-node: span[ptile=M]
			fmt.Fprintf(writer, "#BSUB -n %d\n", rs.GetNtasks())
			if rs.CpusPerTask > 1 {
				fmt.Fprintf(writer, "#BSUB -R \"span[ptile=%d] affinity[cores(%d)]%s\"\n",
					tasksPerNode, rs.CpusPerTask, memStr)
			} else {
				fmt.Fprintf(writer, "#BSUB -R \"span[ptile=%d]%s\"\n", tasksPerNode, memStr)
			}
		default:
			// MPI/Hybrid, free distribution: no Nodes specified, only Ntasks
			fmt.Fprintf(writer, "#BSUB -n %d\n", rs.GetNtasks())
			rStr := ""
			if rs.CpusPerTask > 1 {
				rStr = fmt.Sprintf("affinity[cores(%d)]%s", rs.CpusPerTask, memStr)
			} else {
				rStr = strings.TrimSpace(memStr)
			}
			if rStr != "" {
				fmt.Fprintf(writer, "#BSUB -R \"%s\"\n", rStr)
			}
		}
		if rs.Gpu != nil && rs.Gpu.Count > 0 {
			if rs.Gpu.Type != "" && rs.Gpu.Type != "gpu" {
				fmt.Fprintf(writer, "#BSUB -gpu \"num=%d:gmodel=%s%s\"\n", rs.Gpu.Count, rs.Gpu.Type, lsfGpuOptions(rs.Gpu))
			} else {
				fmt.Fprintf(writer, "#BSUB -gpu \"num=%d%s\"\n", rs.Gpu.Count, lsfGpuOptions(rs.Gpu))
			}
		}
		if rs.Time > 0 {
			fmt.Fprintf(writer, "#BSUB -W %s\n", formatLsfTime(rs.Time))
		}
		if rs.Exclusive {
			fmt.Fprintln(writer, "#BSUB -x")
		}
		// -M: only emitted when the cluster is configured to enforce memory limits.
		// The base value depends on enforcement semantics:
		//   PerProcess (LSB_MEMLIMIT_ENFORCE / LSB_RESOURCE_ENFORCE=memory):
		//     -M is per-process → base = memPerSlotMB
		//   PerJob (LSB_JOB_MEMLIMIT): -M is the total job aggregate →
		//     base = memPerSlotMB × totalSlots (-n value)
		// In both cases -M is set to ceil(base × 110%) to give 10% headroom.
		if memPerSlotMB > 0 {
			enforcement := lsfMemoryEnforcement()
			if enforcement != lsfMemEnforcementNone {
				mBase := memPerSlotMB
				if enforcement == lsfMemEnforcementPerJob {
					totalSlots := int64(rs.GetNtasks())
					if !isMPI {
						totalSlots = int64(rs.CpusPerTask)
					}
					if totalSlots <= 0 {
						totalSlots = 1
					}
					mBase = memPerSlotMB * totalSlots
				}
				mLimit := (mBase*11 + 9) / 10 // ceiling of 110%
				fmt.Fprintf(writer, "#BSUB -M %dMB\n", mLimit)
			}
		}
	}

	fmt.Fprintln(writer, "")

	// LSF's native variables do not give the job geometry, so the script exports it.
	if specs.Spec != nil {
		writeResourceExports(writer, specs.Spec, jobenv.LSF.Job)
	}
	writeLoginNodeExport(writer)

	// Array job: extract input line, set ARRAY_ARGS, and redirect output
	var arrayRows map[string]string
	if jobSpec.Array != nil {
		// LSF is 1-indexed; LSB_JOBINDEX maps directly to the sed line number
		writeArrayBlock(writer, "$LSB_JOBINDEX",
			jobSpec.Array.InputFile, outputDir, safeJobName(jobSpec.Name),
			jobSpec.Array.Count, arraySeparateOutput)
		arrayRows = map[string]string{
			"Array Job ID": "$LSB_JOBID",
			"Array Index":  "$LSB_JOBINDEX",
			"Array File":   arrayFileRef,
			"Array Args":   "$ARRAY_ARGS",
		}
	}

	// Print job information at start
	writeJobHeader(writer, "$LSB_JOBID", specs, units.FormatTimeDetail, jobSpec.Metadata, arrayRows)
	fmt.Fprintln(writer, "")

	// Write the command and capture exit code
	fmt.Fprintln(writer, jobSpec.Command)
	fmt.Fprintln(writer, "_EXIT_CODE=$?")

	// Print completion info
	fmt.Fprintln(writer, "")
	writeJobFooter(writer, "$LSB_JOBID")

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

// buildLsfDepCondition returns the condition expression for bsub -w, or "" if deps is empty.
// Format: done(ID1) && exit(ID2) && ended(ID3)
// afterok→done(), afternotok→exit(), afterany→ended()
func buildLsfDepCondition(deps []Dependency) string {
	var conditions []string
	for _, dep := range deps {
		var lsfFn string
		switch dep.Type {
		case DependencyAfterNotOK:
			lsfFn = "exit"
		case DependencyAfterAny:
			lsfFn = "ended"
		default: // DependencyAfterOK and any unknown type
			lsfFn = "done"
		}
		for _, id := range dep.JobIDs {
			conditions = append(conditions, fmt.Sprintf("%s(%s)", lsfFn, id))
		}
	}
	return strings.Join(conditions, " && ")
}

// buildLsfArgs returns the bsub arguments derived from deps (not including "< scriptPath").
func buildLsfArgs(deps []Dependency) []string {
	var args []string
	if cond := buildLsfDepCondition(deps); cond != "" {
		args = append(args, "-w", cond, "-ti")
	}
	return args
}

func (l *LsfScheduler) Submit(ctx context.Context, scriptPath string, deps []Dependency) (string, error) {
	if err := CheckDependencies(SchedulerLSF, deps); err != nil {
		return "", err
	}
	// LSF reads the script from stdin, so bsub runs under a shell: bsub < script.lsf
	words := append([]string{l.bsubBin}, buildLsfArgs(deps)...)
	shellCmd := utils.ShellWords(words) + " < " + utils.ShellWord(scriptPath)
	output, err := runCommand(ctx, "LSF", "submit", "bash", "-c", shellCmd)
	if err != nil {
		return "", NewSubmissionError("LSF", filepath.Base(scriptPath), string(output), err)
	}

	// Parse job ID from output like "Job <12345> is submitted to queue <normal>."
	matches := l.jobIDRe.FindStringSubmatch(string(output))
	if len(matches) < 2 {
		return "", fmt.Errorf("%w: %s", ErrJobIDParseFailed, string(output))
	}

	jobID := matches[1]
	return jobID, nil
}

// GetClusterInfo retrieves cluster configuration (GPUs, limits)
func (l *LsfScheduler) GetClusterInfo(ctx context.Context) (*ClusterInfo, error) {
	if l.cachedClusterInfo != nil {
		return l.cachedClusterInfo, nil
	}

	info := &ClusterInfo{
		AvailableGpus: make([]GpuInfo, 0),
		Limits:        make([]ResourceLimits, 0),
	}

	// Two lshosts calls: CPUs and memory per host, then one row per GPU.
	if l.lshostsBin != "" {
		maxCpus, maxMem, err := l.getHostResources()
		if err == nil {
			info.MaxCpusPerNode = maxCpus
			info.MaxMemMBPerNode = maxMem
		}

		gpus, err := l.getGpuInfo()
		if err == nil {
			info.AvailableGpus = gpus
		}
	}

	// Get queue limits; pass already-computed host maxima to avoid re-querying.
	if l.bqueuesBin != "" {
		limits, err := l.getQueueLimits(info.MaxCpusPerNode, info.MaxMemMBPerNode, info.AvailableGpus)
		if err == nil {
			info.Limits = limits
		}
	}

	if info.MaxCpusPerNode == 0 && info.MaxMemMBPerNode == 0 && len(info.AvailableGpus) == 0 {
		return nil, ErrClusterInfoUnavailable
	}

	l.cachedClusterInfo = info
	return info, nil
}

// getHostResources queries LSF for the largest host CPU count and memory using lshosts -w.
func (l *LsfScheduler) getHostResources() (int, int64, error) {
	output, err := runCommand(context.Background(), "LSF", "query-hosts", l.lshostsBin, "-w")
	if err != nil {
		return 0, 0, NewClusterError("LSF", "query hosts", withOutput(err, output))
	}
	maxCpus, maxMemMB := parseLshostsResources(string(output))
	return maxCpus, maxMemMB, nil
}

// parseLshostsResources reads lshosts -w rows of
// "HOST_NAME type model cpuf ncpus maxmem maxswp server RESOURCES" and returns the largest
// ncpus and maxmem. A host with "-" for a figure does not count for it.
// https://www.ibm.com/docs/en/SSWRJV_10.1.0/lsf_command_ref/lshosts.1.html
func parseLshostsResources(output string) (int, int64) {
	var maxCpus int
	var maxMemMB int64
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || fields[0] == "HOST_NAME" {
			continue
		}
		if cpus, err := strconv.Atoi(fields[4]); err == nil && cpus > maxCpus {
			maxCpus = cpus
		}
		if memMB, err := parseLsfHostMemoryMB(fields[5]); err == nil && memMB > maxMemMB {
			maxMemMB = memMB
		}
	}
	return maxCpus, maxMemMB
}

// getQueueLimits queries LSF for queue resource limits using bqueues.
// maxCpus/maxMemMB (from getHostResources) are merged in to avoid re-querying hosts.
func (l *LsfScheduler) getQueueLimits(maxCpus int, maxMemMB int64, gpuInfo []GpuInfo) ([]ResourceLimits, error) {
	output, err := runCommand(context.Background(), "LSF", "query-queues", l.bqueuesBin, "-l")
	if err != nil {
		return nil, NewClusterError("LSF", "query queues", withOutput(err, output))
	}

	queueLimits := make(map[string]*ResourceLimits)
	var currentQueue string

	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)

		// Queue name line starts with "QUEUE: "
		if strings.HasPrefix(line, "QUEUE: ") {
			currentQueue = strings.TrimSpace(strings.TrimPrefix(line, "QUEUE:"))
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

		limit := queueLimits[currentQueue]

		// Parse RUNLIMIT (walltime)
		if strings.Contains(line, "RUNLIMIT") {
			// Format: "RUNLIMIT  600.0 min"
			fields := strings.Fields(line)
			for i, field := range fields {
				if field == "RUNLIMIT" && i+1 < len(fields) {
					// Parse value and unit
					var minutes float64
					if _, err := fmt.Sscanf(fields[i+1], "%f", &minutes); err == nil {
						limit.MaxTime = time.Duration(minutes * 60 * float64(time.Second))
					}
					break
				}
			}
		}

		// Parse MEMLIMIT (per-process memory limit)
		if strings.Contains(line, "MEMLIMIT") {
			fields := strings.Fields(line)
			for i, field := range fields {
				if field == "MEMLIMIT" && i+1 < len(fields) {
					// Parse memory value (in MB)
					var memMB int64
					if _, err := fmt.Sscanf(fields[i+1], "%d", &memMB); err == nil && memMB > 0 {
						limit.MaxMemMBPerNode = memMB
					}
					break
				}
			}
		}

		// Parse CPULIMIT or PROCLIMIT
		if strings.Contains(line, "PROCLIMIT") {
			fields := strings.Fields(line)
			for i, field := range fields {
				if field == "PROCLIMIT" && i+1 < len(fields) {
					var procs int
					if _, err := fmt.Sscanf(fields[i+1], "%d", &procs); err == nil && procs > 0 {
						limit.MaxCpusPerNode = procs
					}
					break
				}
			}
		}
	}

	// Merge host-level maxima into each queue that has no config-set value.
	if maxCpus > 0 || maxMemMB > 0 {
		for queueName, limit := range queueLimits {
			if limit.MaxCpusPerNode == 0 && maxCpus > 0 {
				limit.MaxCpusPerNode = maxCpus
			}
			if limit.MaxMemMBPerNode == 0 && maxMemMB > 0 {
				limit.MaxMemMBPerNode = maxMemMB
			}
			queueLimits[queueName] = limit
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

// getGpuInfo queries LSF for the GPUs of every host using lshosts -gpu.
func (l *LsfScheduler) getGpuInfo() ([]GpuInfo, error) {
	output, err := runCommand(context.Background(), "LSF", "query-gpu-info", l.lshostsBin, "-gpu")
	if err != nil {
		return nil, NewClusterError("LSF", "query GPU info", withOutput(err, output))
	}
	return parseLshostsGpu(string(output)), nil
}

// parseLshostsGpu reads lshosts -gpu rows of "HOST_NAME gpu_id gpu_model gpu_driver ...".
// There is one row per GPU, so a model's total is its row count. Models keep the order of
// their first row. The queue is not known, so the partition stays empty.
func parseLshostsGpu(output string) []GpuInfo {
	var gpus []GpuInfo
	idx := make(map[string]int)
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] == "HOST_NAME" {
			continue
		}
		if _, err := strconv.Atoi(fields[1]); err != nil {
			continue
		}
		model := fields[2]
		i, ok := idx[model]
		if !ok {
			gpus = append(gpus, GpuInfo{Type: model})
			i = len(gpus) - 1
			idx[model] = i
		}
		gpus[i].Total++
		gpus[i].Available++ // LSF does not report how many are in use here
	}
	return gpus
}

// parseLsfRunLimit reads the value of bsub -W: [hours:]minutes. "90" is 90 minutes, "1:30" is 1 hour 30 minutes.
func parseLsfRunLimit(s string) (time.Duration, error) {
	bad := fmt.Errorf("%q is not an LSF run limit: use [hours:]minutes", s)
	hours, mins, found := strings.Cut(strings.TrimSpace(s), ":")
	if !found {
		hours, mins = "0", hours
	}
	h, errH := strconv.ParseInt(hours, 10, 64)
	m, errM := strconv.ParseInt(mins, 10, 64)
	if errH != nil || errM != nil || h < 0 || m < 0 {
		return 0, bad
	}
	return time.Duration(h)*time.Hour + time.Duration(m)*time.Minute, nil
}

// parseLsfHostMemoryMB reads an lshosts memory figure such as "31.9G", "65536M" or "262144".
//   - A bare number is KB, the lshosts default. LSF_UNIT_FOR_LIMITS overrides it when set.
//   - "-" means the host did not report it.
func parseLsfHostMemoryMB(memStr string) (int64, error) {
	memStr = strings.ToUpper(strings.TrimSpace(memStr))
	if memStr == "" || memStr == "-" {
		return 0, fmt.Errorf("no memory info")
	}
	digits := strings.TrimRight(memStr, "BKMGTPE")
	value, err := strconv.ParseFloat(digits, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %s", ErrInvalidMemoryFormat, memStr)
	}
	unit := strings.TrimSuffix(strings.TrimPrefix(memStr, digits), "B")
	if unit == "" {
		unit = strings.TrimSuffix(strings.ToUpper(strings.TrimSpace(os.Getenv("LSF_UNIT_FOR_LIMITS"))), "B")
	}
	if unit == "" {
		unit = "K"
	}
	factor := map[string]float64{"K": 1.0 / 1024, "M": 1, "G": 1024, "T": 1024 * 1024}[unit]
	if factor == 0 {
		return 0, fmt.Errorf("%w: %s", ErrInvalidMemoryFormat, memStr)
	}
	return int64(value * factor), nil
}

// parseLsfMemoryWithUnits parses an LSF rusage[mem=] or select[mem=] value to MB.
//   - Per LSF docs, bare numbers in rusage[] and select[] default to MB.
//   - LSF_UNIT_FOR_LIMITS overrides the default when set.
func parseLsfMemoryWithUnits(memStr string) (int64, error) {
	memStr = strings.TrimSpace(memStr)
	if memStr == "" {
		return 0, fmt.Errorf("empty memory string")
	}
	defaultUnit := strings.ToUpper(strings.TrimSpace(os.Getenv("LSF_UNIT_FOR_LIMITS")))
	if defaultUnit == "" {
		defaultUnit = "MB" // rusage[mem=] and select[mem=] default to MB per LSF docs
	}
	result, err := units.ParseMemoryMBWithDefault(memStr, defaultUnit)
	if err != nil {
		return 0, fmt.Errorf("%w: %s", ErrInvalidMemoryFormat, memStr)
	}
	return result, nil
}

// lsfMemEnforcement describes how the cluster enforces -M memory limits.
type lsfMemEnforcement int

const (
	lsfMemEnforcementNone       lsfMemEnforcement = iota
	lsfMemEnforcementPerProcess                   // LSB_MEMLIMIT_ENFORCE=y or LSB_RESOURCE_ENFORCE=memory
	lsfMemEnforcementPerJob                       // LSB_JOB_MEMLIMIT=y: -M is total per-job
)

// lsfMemoryEnforcement returns the memory enforcement mode from the LSF environment.
//   - LSB_JOB_MEMLIMIT=y: -M is a per-job limit.
//   - LSB_MEMLIMIT_ENFORCE=y: -M is a per-process RSS limit.
//   - LSB_RESOURCE_ENFORCE containing "memory": a cgroup per-job limit, with -M as a per-process backstop.
func lsfMemoryEnforcement() lsfMemEnforcement {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("LSB_JOB_MEMLIMIT")), "y") {
		return lsfMemEnforcementPerJob
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("LSB_MEMLIMIT_ENFORCE")), "y") {
		return lsfMemEnforcementPerProcess
	}
	if strings.Contains(strings.ToLower(os.Getenv("LSB_RESOURCE_ENFORCE")), "memory") {
		return lsfMemEnforcementPerProcess
	}
	return lsfMemEnforcementNone
}

// formatLsfTime formats a duration as LSF walltime (HH:MM)
func formatLsfTime(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	total := int64(d.Seconds())
	hours := total / 3600
	minutes := (total % 3600) / 60
	return fmt.Sprintf("%02d:%02d", hours, minutes)
}

// GetJobResources reads the allocated resources from LSF environment variables.
//   - LSF exposes no node count or tasks per node.
//   - LSB_DJOB_NUMPROC or LSB_MAX_NUM_PROCESSORS is the total slot count. Each slot counts as one rank.
//   - LSF sets no variable with a running job's memory, so it is not set.
//   - A job CondaTainer submitted also exports its geometry, which CurrentJobResources reads first.
//   - https://www.ibm.com/docs/en/spectrum-lsf/10.1.0?topic=variables-environment-set-job-execution
func (s *LsfScheduler) GetJobResources() *ResourceSpec {
	if _, ok := os.LookupEnv(jobenv.LSF.Job); !ok {
		return nil
	}
	res := &ResourceSpec{}

	// Each slot is one rank with one CPU.
	if res.Ntasks = jobRankCount(); res.Ntasks > 0 {
		res.CpusPerTask = 1
	}

	if n := jobGpuCount(); n != nil && *n > 0 {
		res.Gpu = &GpuSpec{Count: *n}
	}
	return res
}

// States asks bjobs for the state of each job. A failed bjobs is an error, a job it does not know included.
func (l *LsfScheduler) States(ctx context.Context, ids []string) (map[string]JobState, error) {
	if l.bjobsBin == "" {
		return nil, NewClusterError("LSF", "job status", fmt.Errorf("bjobs not found"))
	}
	return statesEach(ids, func(id string) (JobState, error) {
		out, err := runCommand(ctx, "LSF", "job-status", l.bjobsBin, id)
		if err != nil {
			return JobUnknown, NewClusterError("LSF", "job status", withOutput(err, out))
		}
		return lsfJobState(string(out)), nil
	})
}

// lsfJobState reads the STAT column of the first job bjobs lists.
func lsfJobState(out string) JobState {
	for _, line := range strings.Split(out, "\n")[1:] { // the first line is the header
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		switch fields[2] {
		case "PEND", "WAIT", "PSUSP":
			return JobPending
		case "RUN", "SSUSP", "USUSP", "UNKWN":
			return JobRunning
		case "DONE":
			return JobSuccess
		case "EXIT", "ZOMBI":
			return JobFailed
		}
	}
	return JobUnknown
}

// Cancel runs bkill for each job.
func (l *LsfScheduler) Cancel(ctx context.Context, ids []string) ([]CancelResult, error) {
	bkillBin := siblingBin(l.bsubBin, "bkill")
	if bkillBin == "" {
		return nil, NewClusterError("LSF", "cancel jobs", fmt.Errorf("bkill not found"))
	}
	return cancelEach(ctx, "LSF", bkillBin, ids)
}

// newLsfParser returns a scheduler that only reads directives, with no scheduler installed.
func newLsfParser() *LsfScheduler {
	return &LsfScheduler{directiveRe: regexp.MustCompile(`^\s*#BSUB\s+(.+)$`)}
}
