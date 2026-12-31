package slurm

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/directive"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// slurmDirectives are the #SBATCH lines of a job, without the prefix.
func slurmDirectives(job *model.JobSpec, _ model.Host) ([]string, error) {
	specs := job.Specs
	var d directive.Lines

	// Write the directives not consumed by Spec or Control, with
	// the environment directive replaced by one that copies everything.
	kept, export := slurmFullEnv(specs.RemainingFlags)
	for _, flag := range kept {
		d.Add("%s", flag)
	}
	d.Add("%s", export)

	// Write RuntimeConfig directives
	ctrl := specs.Control
	if ctrl.JobName != "" {
		d.Add("--job-name=%s", ctrl.JobName)
	}
	if ctrl.WorkDir != "" {
		d.Add("--chdir=%s", directive.Quote(ctrl.WorkDir))
	}
	if ctrl.Stdout != "" {
		d.Add("--output=%s", directive.Quote(ctrl.AbsStdout()))
	}
	if ctrl.Stderr != "" {
		d.Add("--error=%s", directive.Quote(ctrl.AbsStderr()))
	}
	if slurmAppendsLog(job) {
		d.Add("%s=append", slurmOpenModeFlag)
	}
	if (ctrl.EmailOnBegin || ctrl.EmailOnEnd || ctrl.EmailOnFail) && !directive.Has(specs.RemainingFlags, "--mail-type") {
		var mailTypes []string
		if ctrl.EmailOnBegin {
			mailTypes = append(mailTypes, "BEGIN")
		}
		if ctrl.EmailOnEnd {
			mailTypes = append(mailTypes, "END")
		}
		if ctrl.EmailOnFail {
			mailTypes = append(mailTypes, "FAIL")
		}
		d.Add("--mail-type=%s", strings.Join(mailTypes, ","))
	}
	if ctrl.MailUser != "" {
		d.Add("--mail-user=%s", ctrl.MailUser)
	}
	if ctrl.Partition != "" {
		d.Add("--partition=%s", ctrl.Partition)
	}
	if ctrl.Account != "" {
		d.Add("--account=%s", ctrl.Account)
	}
	if nodes := ctrl.ExcludedNodes(); len(nodes) > 0 {
		d.Add("--exclude=%s", strings.Join(nodes, ","))
	}

	// Write ResourceSpec directives (only when the resources parsed)
	if specs.Spec != nil {
		rs := specs.Spec

		if !rs.IsMPI() {
			// Pure OpenMP: pin to 1 node and 1 task so --mem is unambiguous.
			d.Add("--nodes=1")
			d.Add("--ntasks=1")
			if rs.CpusPerRank > 0 {
				d.Add("--cpus-per-task=%d", rs.CpusPerRank)
			}
		} else {
			d.Add("--ntasks=%d", rs.GetRanks())
			if rs.Nodes > 0 {
				d.Add("--nodes=%d", rs.Nodes)
			}
			// Calculate and enforce RanksPerNode when both Nodes and Ranks are set
			ranksPerNode := rs.RanksPerNode
			if ranksPerNode == 0 && rs.Nodes > 0 && rs.GetRanks() > 0 {
				// Use ceiling to ensure all tasks fit
				ranksPerNode = (rs.GetRanks() + rs.Nodes - 1) / rs.Nodes
			}
			if ranksPerNode > 0 {
				d.Add("--ntasks-per-node=%d", ranksPerNode)
			}
			if rs.CpusPerRank > 0 {
				d.Add("--cpus-per-task=%d", rs.CpusPerRank)
			}
		}

		if emitMem.Get() {
			if mem := rs.CpuShareMB(); mem > 0 {
				d.Add("--mem-per-cpu=%dmb", mem)
			} else if mem := rs.GetMemPerNodeMB(); mem > 0 {
				d.Add("--mem=%dmb", mem)
			}
		}
		if rs.Time > 0 {
			d.Add("--time=%s", formatSlurmTimeSpec(rs.Time))
		}
		if rs.Gpu != nil && rs.Gpu.Count > 0 {
			flag, count := map[model.GpuShare]string{model.GpuPerRank: "--gpus-per-task", model.GpuPerJob: "--gpus"}[rs.Gpu.Per], rs.Gpu.Count
			if n, ok := rs.GpusPerNode(); ok {
				flag, count = "--gpus-per-node", n
			}
			if rs.Gpu.Type != "" && rs.Gpu.Type != "gpu" {
				d.Add("%s=%s:%d", flag, rs.Gpu.Type, count)
			} else {
				d.Add("%s=%d", flag, count)
			}
		}
		if rs.Exclusive {
			d.Add("--exclusive")
		}
	}

	// Array directive
	if job.Array != nil {
		d.Add("--array=%s", job.Array.Range())
	}

	return d, nil
}

// slurmOpenModeFlag is the directive that says whether a run replaces the log or adds to it.
const slurmOpenModeFlag = "--open-mode"

// slurmAppendsLog reports whether each run of a job adds to its log.
// An array has no log of its own, and a script's own open mode stays.
func slurmAppendsLog(job *model.JobSpec) bool {
	return job.Array == nil && !directive.Has(job.Specs.RemainingFlags, slurmOpenModeFlag)
}

// slurmEmptyLog is the script lines that empty the log on the first run, so an older job's log at that path does not stay.
// Slurm sets SLURM_RESTART_COUNT only in a job that runs again.
func slurmEmptyLog(job *model.JobSpec) string {
	if !slurmAppendsLog(job) {
		return ""
	}
	return "if [ -z \"${SLURM_RESTART_COUNT:-}\" ]; then : > /dev/stdout; : > /dev/stderr; fi\n"
}

// buildSlurmSubmitArgs returns the sbatch argument list for the given deps and script path.
// slurmExportFlag is the directive that sets a job's environment.
const slurmExportFlag = "--export"

// slurmFullEnv returns flags without their --export directive, and the --export
// directive the job is submitted with: ALL, plus the assignments the script's
// own carried. A script that limited the environment is told so, and so is a
// shell that sets SBATCH_EXPORT, which the submit command overrides.
func slurmFullEnv(flags []string) (rest []string, export string) {
	rest, value, found := directive.Take(flags, slurmExportFlag)
	full, limited := directive.FullEnv(value, "ALL", ",")
	export = slurmExportFlag + "=" + full
	if found && limited {
		directive.NoteEnvOverride("Your script sets "+slurmExportFlag+"="+value, export)
	}
	if env := os.Getenv("SBATCH_EXPORT"); env != "" {
		if _, limited := directive.FullEnv(env, "ALL", ","); limited {
			directive.NoteEnvOverride("This shell sets SBATCH_EXPORT="+env, export)
		}
	}
	return rest, export
}

// readSlurmTime reads a SLURM time: "minutes", "minutes:seconds", "hours:minutes:seconds",
// "days-hours", "days-hours:minutes" or "days-hours:minutes:seconds".
// "15:00" is 15 minutes, not 15 hours, and "2-12" is 2 days 12 hours.
func readSlurmTime(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	bad := fmt.Errorf("%q is not a SLURM time", s)
	var days int64
	hasDays := false
	if before, after, found := strings.Cut(s, "-"); found {
		n, err := strconv.ParseInt(before, 10, 64)
		if err != nil {
			return 0, bad
		}
		days, s, hasDays = n, after, true
	}

	parts := strings.Split(s, ":")
	nums := make([]int64, len(parts))
	for i, p := range parts {
		n, err := strconv.ParseInt(p, 10, 64)
		if err != nil || n < 0 {
			return 0, bad
		}
		nums[i] = n
	}

	var h, m, sec int64
	switch {
	case hasDays && len(nums) == 1:
		h = nums[0]
	case hasDays && len(nums) == 2:
		h, m = nums[0], nums[1]
	case len(nums) == 3:
		h, m, sec = nums[0], nums[1], nums[2]
	case !hasDays && len(nums) == 2:
		m, sec = nums[0], nums[1]
	case !hasDays && len(nums) == 1:
		m = nums[0]
	default:
		return 0, bad
	}
	return time.Duration(days*86400+h*3600+m*60+sec) * time.Second, nil
}

// parseSlurmGpu parses a SLURM GPU spec:
//   - "gpu:2" and "a100:1"
//   - "gpu:a100:2"
//   - a MIG profile such as "nvidia_h100_80gb_hbm3_1g.10gb", with an optional ":count"
//   - Several GPU types in one value are an error, and so is a count that is not a whole number.
func parseSlurmGpu(gpuStr string) (*model.GpuSpec, error) {
	if gpuStr == "" {
		return nil, nil
	}
	if strings.ContainsAny(gpuStr, ", \t") {
		return nil, fmt.Errorf("%w: more than one GPU type", model.ErrInvalidGpuSpec)
	}
	spec := &model.GpuSpec{Raw: gpuStr, Type: "gpu", Count: 1}
	parts := strings.Split(gpuStr, ":")
	if len(parts) > 1 || strings.Trim(gpuStr, "0123456789") == "" {
		last := parts[len(parts)-1]
		count, err := strconv.Atoi(last)
		if err != nil {
			if parts[0] != "gpu" || len(parts) != 2 {
				return nil, fmt.Errorf("%w: %q is not a GPU count", model.ErrInvalidGpuSpec, last)
			}
			spec.Type = last // "gpu:a100" is one a100
			return spec, nil
		}
		spec.Count, parts = count, parts[:len(parts)-1]
	}
	if len(parts) > 1 && parts[0] == "gpu" {
		parts = parts[1:]
	}
	if len(parts) > 0 {
		spec.Type = strings.Join(parts, ":")
	}
	return spec, nil
}

func formatSlurmTimeSpec(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	days := int64(d.Hours()) / 24
	if days > 0 {
		rem := d - time.Duration(days*24)*time.Hour
		return fmt.Sprintf("%d-%s", days, units.FormatHMS(rem))
	}
	return units.FormatHMS(d)
}

// slurmZero reports whether a memory value is zero, such as "0" or "0G".
func slurmZero(value string) bool {
	mb, err := directive.ParseMemoryMB(value)
	return err == nil && mb == 0 && strings.Trim(value, "0KMGTBkmgtb") == ""
}

// slurmNoTimeLimit reports whether a time value asks for no limit.
func slurmNoTimeLimit(value string) bool {
	if strings.EqualFold(value, "UNLIMITED") || strings.EqualFold(value, "INFINITE") {
		return true
	}
	d, err := readSlurmTime(value)
	return err == nil && d == 0
}

// slurmNodelistCount counts the nodes a --nodelist value names. It reports false for a file name.
func slurmNodelistCount(list string) (int, bool) {
	if strings.Contains(list, "/") {
		return 0, false
	}
	n := len(expandSlurmNodeList(list))
	return n, n > 0
}

// splitSlurmNodeList splits a node list on the commas outside brackets, so "n[1,3],m" is two entries.
func splitSlurmNodeList(list string) []string {
	out := []string{}
	depth, start := 0, 0
	for i, r := range list {
		switch r {
		case '[':
			depth++
		case ']':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, list[start:i])
				start = i + 1
			}
		}
	}
	out = append(out, list[start:])
	kept := out[:0]
	for _, n := range out {
		if n = strings.TrimSpace(n); n != "" {
			kept = append(kept, n)
		}
	}
	return kept
}
