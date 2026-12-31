package lsf

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/scheduler/directive"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// parseLsf reads the directives of a script.
func parseLsf(scriptPath string, lines []string, h model.Host) (*model.ScriptSpecs, error) {
	lines = directive.HeaderLines(scriptPath, lines, lsfDirectiveLines)
	resources := func(directives []string) (*model.ResourceSpec, []string, error) {
		return parseLsfResources(directives, h)
	}
	return directive.Parse(scriptPath, lines, lsfDirectiveLines, parseLsfControl, resources)
}

var lsfDirectiveRe = regexp.MustCompile(`^\s*#BSUB\s+(.+)$`)

// lsfAttached is a short bsub option with a number joined to it. LSF has options of several letters, so a letter after one is never split off.
var lsfAttached = regexp.MustCompile(`^-[nWM][0-9]`)

// lsfDirectiveLines returns the options of the #BSUB lines, one each.
func lsfDirectiveLines(lines []string) []string {
	directives := make([]string, 0)
	for _, line := range lines {
		if matches := lsfDirectiveRe.FindStringSubmatch(line); matches != nil {
			directives = append(directives, directive.Split(directive.StripComment(matches[1]), lsfAttached)...)
		}
	}
	return directives
}

// parseLsfControl consumes job control fields from the directive list.
// Returns unconsumed directives for parseLsfResources.
func parseLsfControl(directives []string) (model.RuntimeConfig, []string, error) {
	rc := model.RuntimeConfig{}
	remaining := make([]string, 0)
	for _, flag := range directives {
		recognized := true
		switch {
		case directive.Matches(flag, "-J"):
			rc.JobName = lsfWord(flag, "-J")
		case directive.Matches(flag, "-cwd"):
			v, _ := directive.Value(flag, "-cwd")
			rc.WorkDir = directive.AbsPath(directive.Unquote(v))
		case directive.Matches(flag, "-o"):
			v, _ := directive.Value(flag, "-o")
			rc.Stdout = directive.Unquote(v)
		case directive.Matches(flag, "-e"):
			v, _ := directive.Value(flag, "-e")
			rc.Stderr = directive.Unquote(v)
		case flag == "-B":
			rc.EmailOnBegin = true
		case flag == "-N":
			rc.EmailOnEnd = true
		case directive.Matches(flag, "-u"):
			rc.MailUser = lsfWord(flag, "-u")
		case directive.Matches(flag, "-q"):
			rc.Partition = lsfWord(flag, "-q")
		case directive.Matches(flag, "-P"):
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
	value, _ := directive.Value(flag, name)
	return directive.Unquote(value)
}

// lsfSpanInfo accumulates span[...], affinity[core(...)] and the memory from -R.
type lsfSpanInfo struct {
	singleNode bool   // span[hosts=1]
	ptile      int    // span[ptile=M], 0 = not set
	other      string // a span option with no field here, such as "block=2", or ""
	cores      int    // affinity[core(T)], 0 = not set
	memMB      int64  // rusage[mem=X] in MB, 0 = not set
	memPer     string // what X is for: "host", "task", "job", or "" when the script does not say
}

// setMemory writes the memory of rusage[mem=X] to rs, whose tasks are already known.
//   - X for each host is the memory per node. So is any X without -n, since the tasks are not known.
//   - X for each task is divided over the CPUs of a task. A task is one CPU, or T with affinity[core(T)].
//   - X for the job is divided over its nodes, or over its tasks when LSF chooses the nodes.
func (span lsfSpanInfo) setMemory(rs *model.ResourceSpec, hasN bool, h model.Host) {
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

// lsfAffinityRe matches affinity[core(N)] in an LSF -R resource string, which bjobs prints as affinity[core(N)*1].
var lsfAffinityRe = regexp.MustCompile(`affinity\[core\((\d+)\)(?:\*1)?\]`)

// parseLsfResources consumes resource fields from the directive list using a two-pass
// approach so that -n semantics can be resolved after all -R span/affinity info is known.
// Returns nil, all directives and the reason on any parse failure (unparsed).
func parseLsfResources(directives []string, h model.Host) (*model.ResourceSpec, []string, error) {
	defaults := model.GetSpecDefaults()
	rs := &model.ResourceSpec{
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
		case directive.Matches(flag, "-n"):
			_, parseErr = directive.ScanInt(flag, &rawN, "-n")
			hasN = true
		case directive.Matches(flag, "-W"):
			_, parseErr = directive.Scan(flag, &rs.Time, parseLsfRunLimit, "-W")
		case directive.Matches(flag, "-gpu"):
			gpuStr, _ := directive.Value(flag, "-gpu")
			gpuStr = strings.Trim(gpuStr, "\"'")
			if gpu := parseLsfGpuDirective(gpuStr); gpu != nil {
				rs.Gpu = gpu
			}
		case directive.Matches(flag, "-R"):
			resStr, _ := directive.Value(flag, "-R")
			resStr = strings.Trim(resStr, "\"'")
			parseErr = parseLsfRequirement(resStr, rs, &span)
			if parseErr == nil && span.other != "" {
				parseErr = fmt.Errorf("span[%s] is not supported", span.other)
			}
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
			return nil, directives, directive.ValueError(flag, parseErr)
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
				rs.Given.Nodes = true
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
			rs.Given.RanksPerNode = true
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
func lsfGpuOptions(gpu *model.GpuSpec) string {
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
//   - Returns an error if a known key has an invalid value. Another span option is kept in span.other, since a listing reads the rest.
func parseLsfRequirement(resStr string, rs *model.ResourceSpec, span *lsfSpanInfo) error {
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
				key, value, _ := strings.Cut(pair, "=")
				key, value = strings.TrimSpace(key), strings.TrimSpace(value)
				switch key {
				case "hosts":
					n, err := strconv.Atoi(value)
					if err != nil {
						return fmt.Errorf("invalid span[hosts=] value %q: %w", value, err)
					}
					if n == 1 {
						span.singleNode = true
					} else {
						directive.Warn("LSF: span[hosts=%d] > 1 is not supported; ignoring (use span[ptile=M] for multi-node)", n)
					}
				case "ptile":
					n, err := strconv.Atoi(value)
					if err != nil {
						return fmt.Errorf("invalid span[ptile=] value %q: %w", value, err)
					}
					span.ptile = n
				default:
					span.other = strings.TrimSpace(pair)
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
				err = model.ErrInvalidMemoryFormat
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
			rs.Gpu = &model.GpuSpec{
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
func parseLsfGpuDirective(gpuStr string) *model.GpuSpec {
	if gpuStr == "" {
		return nil
	}

	spec := &model.GpuSpec{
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
			number, per, _ := strings.Cut(value, "/")
			if count, err := strconv.Atoi(strings.TrimSpace(number)); err == nil {
				spec.Count = count
			}
			if strings.TrimSpace(per) == "task" {
				spec.Per = model.GpuPerRank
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
	rest, value, found := directive.Take(flags, "-env")
	if !found {
		return flags
	}
	full, limited := directive.FullEnv(value, "all", ", ")
	env := `-env "` + full + `"`
	if limited {
		directive.NoteEnvOverride("Your script sets -env "+value, env)
	}
	return append(rest, env)
}

const (
	lsfMemEnforcementNone       lsfMemEnforcement = iota
	lsfMemEnforcementPerProcess                   // LSB_MEMLIMIT_ENFORCE=y or LSB_RESOURCE_ENFORCE=memory
	lsfMemEnforcementPerJob                       // LSB_JOB_MEMLIMIT=y: -M is total per-job
)
