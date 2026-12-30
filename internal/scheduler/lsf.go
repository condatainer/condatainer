package scheduler

import (
	"fmt"
	"os"
	"regexp"
	"slices"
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
func parseLsf(scriptPath string, lines []string, h Host) (*ScriptSpecs, error) {
	lines = headerLines(scriptPath, lines, lsfDirectiveLines)
	resources := func(directives []string) (*ResourceSpec, []string, error) { return parseLsfResources(directives, h) }
	return parseScript(scriptPath, lines, lsfDirectiveLines, parseLsfControl, resources)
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
			rc.JobName = lsfWord(flag, "-J")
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
			rc.MailUser = lsfWord(flag, "-u")
		case flagMatches(flag, "-q"):
			rc.Partition = lsfWord(flag, "-q")
		case flagMatches(flag, "-P"):
			rc.Account = lsfWord(flag, "-P")
		default:
			recognized = false
		}
		if !recognized {
			remaining = append(remaining, flag)
		}
	}
	return rc, remaining, nil
}

// lsfWord is the value of an option without the quotes around it.
func lsfWord(flag, name string) string {
	value, _ := flagValue(flag, name)
	return unquotePath(value)
}

// lsfSpanInfo accumulates span[...], affinity[core(...)] and the memory from -R.
type lsfSpanInfo struct {
	singleNode bool   // span[hosts=1]
	ptile      int    // span[ptile=M], 0 = not set
	cores      int    // affinity[core(T)], 0 = not set
	memMB      int64  // rusage[mem=X] in MB, 0 = not set
	memPer     string // what X is for: "host", "task", "job", or "" when the script does not say
}

// setMemory writes the memory of rusage[mem=X] to rs, whose tasks are already known.
//   - X for each host is the memory per node. So is any X without -n, since the tasks are not known.
//   - X for each task is divided over the CPUs of a task. A task is one CPU, or T with affinity[core(T)].
//   - X for the job is divided over its nodes, or over its tasks when LSF chooses the nodes.
func (span lsfSpanInfo) setMemory(rs *ResourceSpec, hasN bool, h Host) {
	per := span.memPer
	if per == "" && lsfReservesPerTask(h) {
		per = "task"
	}
	cpus := int64(max(span.cores, 1))
	switch {
	case hasN && per == "task":
		rs.MemPerCpuMB, rs.MemPerNodeMB = span.memMB/cpus, 0
	case hasN && per == "job" && rs.Nodes == 0:
		all := cpus * int64(max(rs.Ranks, 1))
		rs.MemPerCpuMB, rs.MemPerNodeMB = (span.memMB+all-1)/all, 0
	case hasN && per == "job":
		rs.MemPerNodeMB = (span.memMB + int64(rs.Nodes) - 1) / int64(rs.Nodes)
	default:
		rs.MemPerNodeMB = span.memMB
	}
}

// lsfAffinityRe matches affinity[core(N)] in an LSF -R resource string.
var lsfAffinityRe = regexp.MustCompile(`affinity\[core\((\d+)\)\]`)

// parseLsfResources consumes resource fields from the directive list using a two-pass
// approach so that -n semantics can be resolved after all -R span/affinity info is known.
// Returns nil, all directives and the reason on any parse failure (unparsed).
func parseLsfResources(directives []string, h Host) (*ResourceSpec, []string, error) {
	defaults := GetSpecDefaults()
	rs := &ResourceSpec{
		CpusPerRank:  defaults.CpusPerRank,
		RanksPerNode: defaults.RanksPerNode,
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
				// Hybrid single-node: -n is number of processes; affinity[core(T)] is CPUs per process.
				// slot = one process = T cores; -n M → M processes × T cores on one node.
				rs.Ranks = rawN
				rs.RanksPerNode = rawN
				rs.CpusPerRank = span.cores
			} else {
				// OpenMP single-node: slot = one core; -n N means N CPU slots (cores).
				// 1 process uses all N cores. The site decides whether rusage[mem=X] is for each core or for the host.
				rs.Ranks = 1
				rs.RanksPerNode = 1
				rs.CpusPerRank = rawN
			}
		case span.ptile > 0:
			// MPI (±OpenMP): -n is the ranks; ptile is the ranks per node.
			// Use ceiling division to calculate nodes when not evenly divisible.
			rs.Ranks = rawN
			rs.RanksPerNode = span.ptile
			rs.Nodes = (rawN + span.ptile - 1) / span.ptile // ceiling division
			if span.cores > 0 {
				rs.CpusPerRank = span.cores // MPI+OpenMP: affinity sets thread count
			} else {
				rs.CpusPerRank = 1 // pure MPI: single-threaded ranks
			}
		default:
			// No span: -n is the ranks, free distribution (no ptile constraint).
			// Nodes=0 and RanksPerNode=0 signal "unspecified" — generation omits span.
			// affinity[core(T)] without ptile → hybrid free-dist; otherwise pure MPI.
			rs.Nodes = 0
			rs.Ranks = rawN
			rs.RanksPerNode = 0
			if span.cores > 0 {
				rs.CpusPerRank = span.cores // affinity[core(T)] without ptile → hybrid
			} else {
				rs.CpusPerRank = 1 // pure MPI
			}
		}
	}
	if span.memMB > 0 {
		span.setMemory(rs, hasN, h)
	}

	return rs, remaining, nil
}

// lsfModelled are the parts of an -R string that parseLsfRequirement reads.
var lsfModelled = regexp.MustCompile(`(span|rusage)\[[^\]]*\]|affinity\[core\(\d+\)\]`)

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
//   - Supports: rusage[mem=N], rusage[ngpus_physical=N], span[hosts=1], span[ptile=M], affinity[core(T)].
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

	// Look for affinity[core(N)] block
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
			amount, per, _ := strings.Cut(value, "/")
			mem, err := parseLsfMemoryWithUnits(amount)
			if err == nil && per != "" && per != "host" && per != "task" && per != "job" {
				err = ErrInvalidMemoryFormat
			}
			if err != nil {
				return fmt.Errorf("invalid rusage[mem=] value %q: %w", value, err)
			}
			span.memMB, span.memPer = mem, per // resolved in Pass 2, once the tasks are known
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

// lsfArrayLimit is what follows the index list of an array that runs a limited number of tasks at once, such as "%2".
func lsfArrayLimit(a *ArraySpec) string {
	if a.Limit <= 0 {
		return ""
	}
	return fmt.Sprintf("%%%d", a.Limit)
}

// lsfDirectives are the #BSUB lines of a job, without the prefix.
func lsfDirectives(job *JobSpec, h Host) ([]string, error) {
	specs := job.Specs
	var d directiveLines

	// A script's own -M is kept, and then no limit is computed.
	scriptLimitsMemory := slices.ContainsFunc(specs.RemainingFlags, func(flag string) bool { return flagMatches(flag, "-M") })
	// A script that names its hosts with -m is not narrowed by scheduler.exclude_nodes, only by the job's own list.
	excluded := specs.Control.ExcludedNodes()
	if specs.Control.ExcludeNodes == nil && slices.ContainsFunc(specs.RemainingFlags, func(flag string) bool { return flagMatches(flag, "-m") }) {
		excluded = nil
	}
	for _, flag := range lsfFullEnv(specs.RemainingFlags) {
		d.add("%s", flag)
	}

	// Add job name if specified; for array jobs embed the range inside the name
	if specs.Control.JobName != "" {
		if job.Array != nil {
			d.add("-J \"%s[1-%d]%s\"", directiveEscape.Replace(specs.Control.JobName), job.Array.Count, lsfArrayLimit(job.Array))
		} else {
			d.add("-J %s", directivePath(specs.Control.JobName))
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
		d.add("-u %s", directivePath(specs.Control.MailUser))
	}
	if specs.Control.Partition != "" {
		d.add("-q %s", directivePath(specs.Control.Partition))
	}
	if specs.Control.Account != "" {
		d.add("-P %s", directivePath(specs.Control.Account))
	}
	if len(excluded) > 0 {
		d.add("-R \"select[hname!='%s']\"", strings.Join(excluded, "' && hname!='"))
	}

	// Resource directives — only when Spec is available
	if specs.Spec != nil {
		rs := specs.Spec

		// The memory of a slot, which is what -M limits.
		// Ceiling-divide per-node MB by slotsPerNode to get per-slot MB.
		// MPI jobs: slot = one rank (slotsPerNode = RanksPerNode).
		// OpenMP / single-node / no-span: slot = one CPU (slotsPerNode = CpusPerRank).
		// isMPI = GetRanks() > 1 (uses Ranks if set, else Nodes×RanksPerNode, min 1).
		// Three generation paths:
		//   !isMPI                     → OpenMP: span[hosts=1]
		//   isMPI && RanksPerNode > 0  → MPI/Hybrid with known ptile: span[ptile=M]
		//   isMPI && RanksPerNode == 0 → free distribution: no span, just -n Ranks
		isMPI := rs.IsMPI()
		// Calculate RanksPerNode when both Nodes and Ranks are set but RanksPerNode is not
		ranksPerNode := rs.RanksPerNode
		if ranksPerNode == 0 && rs.Nodes > 0 && rs.GetRanks() > 0 {
			// Use ceiling to ensure all ranks fit
			ranksPerNode = (rs.GetRanks() + rs.Nodes - 1) / rs.Nodes
		}

		// Per-slot memory (MB) = MemPerCpuMB × affinity_cores.
		// Hybrid uses affinity[core(CpusPerRank)]; all other cases affinity_cores = 1.
		var memPerSlotMB int64
		if rs.MemPerCpuMB > 0 {
			cpuPerSlot := 1
			if isMPI && rs.CpusPerRank > 1 {
				cpuPerSlot = rs.CpusPerRank
			}
			memPerSlotMB = rs.MemPerCpuMB * int64(cpuPerSlot)
		} else if rs.MemPerNodeMB > 0 {
			// Per-node → per-slot: divide by slotsPerNode.
			// Use calculated ranksPerNode if available; otherwise fall back to slotsPerNode=1.
			slotsPerNode := 1
			if isMPI {
				if ranksPerNode > 0 {
					slotsPerNode = ranksPerNode
				}
			} else {
				if rs.CpusPerRank > 0 {
					slotsPerNode = rs.CpusPerRank
				}
			}
			memPerSlotMB = (rs.MemPerNodeMB + int64(slotsPerNode) - 1) / int64(slotsPerNode)
		}
		memStr := ""
		if memPerSlotMB > 0 {
			memStr = fmt.Sprintf(" rusage[mem=%s]", lsfMemoryRequest(rs, isMPI, ranksPerNode, memPerSlotMB, h))
		}

		switch {
		case !isMPI:
			// OpenMP / single-node: -n = total CPUs; span[hosts=1]
			if rs.CpusPerRank > 0 {
				d.add("-n %d", rs.CpusPerRank)
			}
			d.add("-R \"span[hosts=1]%s\"", memStr)
		case ranksPerNode > 0:
			// MPI/Hybrid with known ranks per node: span[ptile=M]
			d.add("-n %d", rs.GetRanks())
			if rs.CpusPerRank > 1 {
				d.add("-R \"span[ptile=%d] affinity[core(%d)]%s\"",
					ranksPerNode, rs.CpusPerRank, memStr)
			} else {
				d.add("-R \"span[ptile=%d]%s\"", ranksPerNode, memStr)
			}
		default:
			// MPI/Hybrid, free distribution: no Nodes specified, only Ranks
			d.add("-n %d", rs.GetRanks())
			rStr := ""
			if rs.CpusPerRank > 1 {
				rStr = fmt.Sprintf("affinity[core(%d)]%s", rs.CpusPerRank, memStr)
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
		if memPerSlotMB > 0 && !scriptLimitsMemory {
			enforcement := lsfMemoryEnforcement()
			if enforcement != lsfMemEnforcementNone {
				mBase := memPerSlotMB
				if enforcement == lsfMemEnforcementPerJob {
					totalSlots := int64(rs.GetRanks())
					if !isMPI {
						totalSlots = int64(rs.CpusPerRank)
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

// lsfMemoryRequest is the value of rusage[mem=], in the terms of the site: for each task, or for each host.
//   - Tasks that LSF spreads as it likes have no known number on a host, so theirs says /task.
func lsfMemoryRequest(rs *ResourceSpec, isMPI bool, ranksPerNode int, perSlotMB int64, h Host) string {
	slots := rs.CpusPerRank
	if isMPI {
		slots = ranksPerNode
	}
	switch {
	case lsfReservesPerTask(h):
		return fmt.Sprintf("%dMB", perSlotMB)
	case rs.MemPerCpuMB == 0:
		return fmt.Sprintf("%dMB", rs.MemPerNodeMB)
	case isMPI && ranksPerNode == 0:
		return fmt.Sprintf("%dMB/task", perSlotMB)
	}
	return fmt.Sprintf("%dMB", perSlotMB*int64(max(slots, 1)))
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
	defaultUnit := strings.ToUpper(lsfConf("LSF_UNIT_FOR_LIMITS"))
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

// lsfMemoryEnforcement returns the memory enforcement mode of the site.
//   - LSB_JOB_MEMLIMIT=y: -M is a per-job limit.
//   - LSB_MEMLIMIT_ENFORCE=y: -M is a per-process RSS limit.
//   - LSB_RESOURCE_ENFORCE containing "memory": a cgroup per-job limit, with -M as a per-process backstop.
func lsfMemoryEnforcement() lsfMemEnforcement {
	if strings.EqualFold(lsfConf("LSB_JOB_MEMLIMIT"), "y") {
		return lsfMemEnforcementPerJob
	}
	if strings.EqualFold(lsfConf("LSB_MEMLIMIT_ENFORCE"), "y") {
		return lsfMemEnforcementPerProcess
	}
	if strings.Contains(strings.ToLower(lsfConf("LSB_RESOURCE_ENFORCE")), "memory") {
		return lsfMemEnforcementPerProcess
	}
	return lsfMemEnforcementNone
}

// formatLsfTime is a duration as LSF walltime (HH:MM). Seconds round up to a minute, since LSF ends a job of 00:00 at once.
func formatLsfTime(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	minutes := int64((d + time.Minute - 1) / time.Minute)
	return fmt.Sprintf("%02d:%02d", minutes/60, minutes%60)
}

// lsfJobResources reads the allocated resources from LSF environment variables.
//   - CpusPerRank is not set. The slot count does not tell one rank with 4 CPUs from 4 ranks with one.
//   - LSF sets no variable with a running job's memory, so it is not set.
//   - A job CondaTainer submitted also exports its geometry, which CurrentJobResources reads first.
//   - https://www.ibm.com/docs/en/spectrum-lsf/10.1.0?topic=variables-environment-set-job-execution
func lsfJobResources() *ResourceSpec {
	if _, ok := os.LookupEnv(jobenv.LSF.Job); !ok {
		return nil
	}
	return &ResourceSpec{Gpu: cudaGpus()}
}
