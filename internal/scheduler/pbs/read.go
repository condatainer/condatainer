package pbs

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/directive"
	"github.com/condatainer/condatainer/internal/scheduler/model"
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
			kb, err := parsePbsMemory(strings.TrimPrefix(part, "mem="))
			if err != nil {
				return chunk, fmt.Errorf("invalid mem value %q: %w", part, err)
			}
			chunk.memMB = (kb + 1023) / 1024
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
func parsePbs(scriptPath string, lines []string, _ model.Host) (*model.ScriptSpecs, error) {
	lines = directive.HeaderLines(scriptPath, lines, pbsDirectiveLines)
	return directive.Parse(scriptPath, lines, pbsDirectiveLines, parsePbsControl, parsePbsResources)
}

var pbsDirectiveRe = regexp.MustCompile(`^\s*#PBS\s+(.+)$`)

// pbsAttached is a short qsub option that takes a value, with the value joined to it.
var pbsAttached = regexp.MustCompile(`^-[aAcCejJklmMNopPqrRSuvW][^\s=]`)

// pbsDirectiveLines returns the options of the #PBS lines, one each.
func pbsDirectiveLines(lines []string) []string {
	var out []string
	for _, line := range lines {
		if m := pbsDirectiveRe.FindStringSubmatch(line); m != nil {
			out = append(out, directive.Split(directive.StripComment(m[1]), pbsAttached)...)
		}
	}
	return out
}

// parsePbsControl consumes PBS job control directives (name, I/O, email) from the directive list.
//   - Returns the populated RuntimeConfig, unconsumed directives, and any critical error.
//   - PBS control fields never hard-fail — unknown or malformed control flags are passed through.
func parsePbsControl(directives []string) (model.RuntimeConfig, []string, error) {
	var rc model.RuntimeConfig
	var unconsumed []string

	for _, flag := range directives {
		consumed := true
		switch {
		case directive.Matches(flag, "-N"):
			rc.JobName, _ = directive.Value(flag, "-N")
		case directive.Matches(flag, "-o"):
			v, _ := directive.Value(flag, "-o")
			rc.Stdout = directive.Unquote(v)
		case directive.Matches(flag, "-e"):
			v, _ := directive.Value(flag, "-e")
			rc.Stderr = directive.Unquote(v)
		case directive.Matches(flag, "-q"):
			rc.Partition, _ = directive.Value(flag, "-q")
		case directive.Matches(flag, "-A"):
			rc.Account, _ = directive.Value(flag, "-A")
		case directive.Matches(flag, "-M"):
			rc.MailUser, _ = directive.Value(flag, "-M")
		case directive.Matches(flag, "-m"):
			mailOpts, _ := directive.Value(flag, "-m")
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
func parsePbsResources(directives []string) (*model.ResourceSpec, []string, error) {
	defaults := model.GetSpecDefaults()
	rs := &model.ResourceSpec{
		CpusPerRank:  defaults.CpusPerRank,
		RanksPerNode: defaults.RanksPerNode,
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
			return nil, directives, directive.ValueError(flag, err)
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
func parsePbsResourceList(resourceStr string, rs *model.ResourceSpec) (rest []string, err error) {
	// Split by comma, but be careful with select= which can have colons
	resources := strings.Split(resourceStr, ",")

	for _, res := range resources {
		res = strings.TrimSpace(res)
		if res == "" {
			continue
		}

		// Handle select=N:ncpus=M:mpiprocs=P:mem=X[+N2:ncpus=M2:mpiprocs=P2:...] format
		// The "+" separates chunk groups for heterogeneous jobs.
		// Just need to make sure that PerTask resources are uniform across chunks; total Nodes and Ranks can be aggregated.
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
				// CpusPerRank must be uniform across all chunks. Memory must be uniform either per CPU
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
				firstCpusPerRank := chunks[0].ncpus / firstMPI
				if err := checkOmpThreads(chunks[0], firstCpusPerRank); err != nil {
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
					if chunk.ncpus/nMPI != firstCpusPerRank {
						return nil, fmt.Errorf("different CPUs per rank across + chunks (%d vs %d)", chunk.ncpus/nMPI, firstCpusPerRank)
					}
					if err := checkOmpThreads(chunk, firstCpusPerRank); err != nil {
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
				// CpusPerRank and memory are uniform: aggregate and populate ResourceSpec.
				// The spec holds one number of ranks per chunk, so only the last chunk can have fewer.
				totalNodes, totalTasks := 0, 0
				for i, chunk := range chunks {
					nMPI, last := max(chunk.mpiprocs, 1), i == len(chunks)-1 && chunk.count == 1
					if nMPI != firstMPI && (!last || nMPI > firstMPI) {
						return nil, fmt.Errorf("chunks have different numbers of ranks (%d and %d); only the last chunk may have fewer", firstMPI, nMPI)
					}
					totalNodes += chunk.count
					totalTasks += chunk.count * max(chunk.mpiprocs, 1)
				}
				rs.Nodes = totalNodes
				rs.Ranks = totalTasks
				rs.RanksPerNode = firstMPI
				rs.CpusPerRank = firstCpusPerRank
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
				rs.RanksPerNode = firstNTasks
				rs.Ranks = rs.Nodes * firstNTasks
				if chunks[0].ncpus%firstNTasks != 0 {
					return nil, fmt.Errorf("ncpus=%d not evenly divisible by mpiprocs=%d; resource directives not parsed", chunks[0].ncpus, firstNTasks)
				}
				rs.CpusPerRank = chunks[0].ncpus / firstNTasks
				if err := checkOmpThreads(chunks[0], rs.CpusPerRank); err != nil {
					return nil, err
				}
				rs.MemPerNodeMB = chunks[0].memMB
				rs.SelectExtra = chunks[0].extra
				if chunks[0].ngpus > 0 {
					rs.Gpu = &model.GpuSpec{Type: "gpu", Count: chunks[0].ngpus}
				}
			}
			rs.Given.RanksPerNode = rs.IsMPI()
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
func parsePbsResource(res string, rs *model.ResourceSpec) (used bool, err error) {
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
