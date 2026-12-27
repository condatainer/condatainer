package scheduler

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/utils/units"
)

var lsfKind = &Kind{
	Type:   SchedulerLSF,
	submit: "bsub",
	open:   func(bin string) Client { return newLsfClient(bin) },
	env:    jobenv.LSF,

	JobID:        func() string { return os.Getenv(jobenv.LSF.JobID) },
	Resources:    lsfJobResources,
	JobIDExpr:    "${" + jobenv.LSF.JobID + "}",
	NodeNameExpr: "${LSB_HOSTS%% *}",

	MultiRank: true, LogsIntoFolder: true,

	parse:  parseLsf,
	prefix: "#BSUB",
	controlFlags: map[string][]string{
		"#NAME":      {"-J"},
		"#OUTPUT":    {"-o"},
		"#ERROR":     {"-e"},
		"#PARTITION": {"-q"},
		"#ACCOUNT":   {"-P"},
	},
	dependencies: []string{DependencyAfterOK, DependencyAfterNotOK, DependencyAfterAny},
	script: scriptParts{
		ext: ".lsf", directives: lsfDirectives,
		jobID: "$LSB_JOBID", arrayJobID: "$LSB_JOBID", arrayIndex: "$LSB_JOBINDEX",
	},
}

// parseLsf reads the directives of a script.
func parseLsf(scriptPath string, lines []string) (*ScriptSpecs, error) {
	lines = headerLines(scriptPath, lines, lsfDirectiveLines)
	return parseScript(scriptPath, lines, lsfDirectiveLines, parseLsfControl, parseLsfResources)
}

var lsfDirectiveRe = regexp.MustCompile(`^\s*#BSUB\s+(.+)$`)

// lsfAttached is a short bsub option with a number joined to it. LSF has options of several letters, so a letter after one is never split off.
var lsfAttached = regexp.MustCompile(`^-[nWM][0-9]`)

// lsfDirectiveLines returns the options of the #BSUB lines, one each.
func lsfDirectiveLines(lines []string) []string {
	directives := make([]string, 0)
	for _, line := range lines {
		if matches := lsfDirectiveRe.FindStringSubmatch(line); matches != nil {
			directives = append(directives, splitDirective(stripInlineComment(matches[1]), lsfAttached)...)
		}
	}
	return directives
}

// parseLsfControl consumes job control fields from the directive list.
// Returns unconsumed directives for parseLsfResources.
func parseLsfControl(directives []string) (RuntimeConfig, []string, error) {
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

// parseLsfResources consumes resource fields from the directive list using a two-pass
// approach so that -n semantics can be resolved after all -R span/affinity info is known.
// Returns nil, all directives and the reason on any parse failure (unparsed).
func parseLsfResources(directives []string) (*ResourceSpec, []string, error) {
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
			parseErr = parseLsfRequirement(resStr, rs, &span)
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

// lsfModelled are the parts of an -R string that parseLsfRequirement reads.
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

// parseLsfRequirement parses LSF -R resource requirement strings into a ResourceSpec and accumulates span/affinity info in span.
//   - Supports: rusage[mem=N], rusage[ngpus_physical=N], span[hosts=1], span[ptile=M], affinity[cores(T)].
//   - Returns an error if a known key has an invalid value.
func parseLsfRequirement(resStr string, rs *ResourceSpec, span *lsfSpanInfo) error {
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

// lsfDirectives are the #BSUB lines of a job, without the prefix.
func lsfDirectives(job *JobSpec) ([]string, error) {
	specs := job.Specs
	var d directiveLines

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
		d.add("%s", flag)
	}

	// Add job name if specified; for array jobs embed the range inside the name
	if specs.Control.JobName != "" {
		if job.Array != nil {
			d.add("-J \"%s[%s]\"", specs.Control.JobName, arrayRange(job.Array))
		} else {
			d.add("-J %s", specs.Control.JobName)
		}
	}

	// Add custom stdout if specified
	if specs.Control.WorkDir != "" {
		d.add("-cwd %s", directivePath(specs.Control.WorkDir))
	}
	if specs.Control.Stdout != "" {
		d.add("-o %s", directivePath(specs.Control.AbsStdout()))
	}
	if specs.Control.Stderr != "" {
		d.add("-e %s", directivePath(specs.Control.AbsStderr()))
	}

	// Add email notifications if specified
	if specs.Control.EmailOnBegin {
		d.add("-B")
	}
	if specs.Control.EmailOnEnd {
		d.add("-N")
	}
	if specs.Control.MailUser != "" {
		d.add("-u %s", specs.Control.MailUser)
	}
	if specs.Control.Partition != "" {
		d.add("-q %s", specs.Control.Partition)
	}
	if specs.Control.Account != "" {
		d.add("-P %s", specs.Control.Account)
	}
	if len(excluded) > 0 {
		d.add("-m \"all ~%s\"", strings.Join(excluded, " ~"))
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
				d.add("-n %d", rs.CpusPerTask)
			}
			d.add("-R \"span[hosts=1]%s\"", memStr)
		case tasksPerNode > 0:
			// MPI/Hybrid with known tasks-per-node: span[ptile=M]
			d.add("-n %d", rs.GetNtasks())
			if rs.CpusPerTask > 1 {
				d.add("-R \"span[ptile=%d] affinity[cores(%d)]%s\"",
					tasksPerNode, rs.CpusPerTask, memStr)
			} else {
				d.add("-R \"span[ptile=%d]%s\"", tasksPerNode, memStr)
			}
		default:
			// MPI/Hybrid, free distribution: no Nodes specified, only Ntasks
			d.add("-n %d", rs.GetNtasks())
			rStr := ""
			if rs.CpusPerTask > 1 {
				rStr = fmt.Sprintf("affinity[cores(%d)]%s", rs.CpusPerTask, memStr)
			} else {
				rStr = strings.TrimSpace(memStr)
			}
			if rStr != "" {
				d.add("-R \"%s\"", rStr)
			}
		}
		if rs.Gpu != nil && rs.Gpu.Count > 0 {
			if rs.Gpu.Type != "" && rs.Gpu.Type != "gpu" {
				d.add("-gpu \"num=%d:gmodel=%s%s\"", rs.Gpu.Count, rs.Gpu.Type, lsfGpuOptions(rs.Gpu))
			} else {
				d.add("-gpu \"num=%d%s\"", rs.Gpu.Count, lsfGpuOptions(rs.Gpu))
			}
		}
		if rs.Time > 0 {
			d.add("-W %s", formatLsfTime(rs.Time))
		}
		if rs.Exclusive {
			d.add("-x")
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
				d.add("-M %dMB", mLimit)
			}
		}
	}

	return d, nil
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

// lsfJobResources reads the allocated resources from LSF environment variables.
//   - LSF exposes no node count or tasks per node.
//   - LSB_DJOB_NUMPROC or LSB_MAX_NUM_PROCESSORS is the total slot count. Each slot counts as one rank.
//   - LSF sets no variable with a running job's memory, so it is not set.
//   - A job CondaTainer submitted also exports its geometry, which CurrentJobResources reads first.
//   - https://www.ibm.com/docs/en/spectrum-lsf/10.1.0?topic=variables-environment-set-job-execution
func lsfJobResources() *ResourceSpec {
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
