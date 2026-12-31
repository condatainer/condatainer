package lsf

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/directive"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// lsfArrayLimit is what follows the index list of an array that runs a limited number of tasks at once, such as "%2".
func lsfArrayLimit(a *model.ArraySpec) string {
	if a.Limit <= 0 {
		return ""
	}
	return fmt.Sprintf("%%%d", a.Limit)
}

// lsfDirectives are the #BSUB lines of a job, without the prefix.
func lsfDirectives(job *model.JobSpec, h model.Host) ([]string, error) {
	specs := job.Specs
	var d directive.Lines

	// A script's own -M is kept, and then no limit is computed.
	scriptLimitsMemory := slices.ContainsFunc(specs.RemainingFlags, func(flag string) bool { return directive.Matches(flag, "-M") })
	// A script that names its hosts with -m is not narrowed by scheduler.exclude_nodes, only by the job's own list.
	excluded := specs.Control.ExcludedNodes()
	if specs.Control.ExcludeNodes == nil && slices.ContainsFunc(specs.RemainingFlags, func(flag string) bool { return directive.Matches(flag, "-m") }) {
		excluded = nil
	}
	for _, flag := range lsfFullEnv(specs.RemainingFlags) {
		d.Add("%s", flag)
	}

	// Add job name if specified; for array jobs embed the range inside the name
	if specs.Control.JobName != "" {
		if job.Array != nil {
			d.Add("-J \"%s[1-%d]%s\"", directive.Escape.Replace(specs.Control.JobName), job.Array.Count, lsfArrayLimit(job.Array))
		} else {
			d.Add("-J %s", directive.Quote(specs.Control.JobName))
		}
	}

	// Add custom stdout if specified
	if specs.Control.WorkDir != "" {
		d.Add("-cwd %s", directive.Quote(specs.Control.WorkDir))
	}
	if specs.Control.Stdout != "" {
		d.Add("-o %s", directive.Quote(specs.Control.AbsStdout()))
	}
	if specs.Control.Stderr != "" {
		d.Add("-e %s", directive.Quote(specs.Control.AbsStderr()))
	}

	// Add email notifications if specified
	if specs.Control.EmailOnBegin {
		d.Add("-B")
	}
	if specs.Control.EmailOnEnd {
		d.Add("-N")
	}
	if specs.Control.MailUser != "" {
		d.Add("-u %s", directive.Quote(specs.Control.MailUser))
	}
	if specs.Control.Partition != "" {
		d.Add("-q %s", directive.Quote(specs.Control.Partition))
	}
	if specs.Control.Account != "" {
		d.Add("-P %s", directive.Quote(specs.Control.Account))
	}
	if len(excluded) > 0 {
		d.Add("-R \"select[hname!='%s']\"", strings.Join(excluded, "' && hname!='"))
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
		if isMPI && rs.MemPerRankMB > 0 {
			memPerSlotMB = rs.MemPerRankMB
		} else if rs.MemPerCpuMB > 0 {
			cpuPerSlot := 1
			if isMPI && rs.CpusPerRank > 1 {
				cpuPerSlot = rs.CpusPerRank
			}
			memPerSlotMB = rs.MemPerCpuMB * int64(cpuPerSlot)
		} else if perNode := rs.GetMemPerNodeMB(); perNode > 0 {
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
			memPerSlotMB = (perNode + int64(slotsPerNode) - 1) / int64(slotsPerNode)
		}
		memStr := ""
		if memPerSlotMB > 0 {
			memStr = fmt.Sprintf(" rusage[mem=%s]", lsfMemoryRequest(rs, isMPI, ranksPerNode, memPerSlotMB, h))
		}

		switch {
		case !isMPI:
			// OpenMP / single-node: -n = total CPUs; span[hosts=1]
			if rs.CpusPerRank > 0 {
				d.Add("-n %d", rs.CpusPerRank)
			}
			d.Add("-R \"span[hosts=1]%s\"", memStr)
		case ranksPerNode > 0:
			// MPI/Hybrid with known ranks per node: span[ptile=M]
			d.Add("-n %d", rs.GetRanks())
			if rs.CpusPerRank > 1 {
				d.Add("-R \"span[ptile=%d] affinity[core(%d)]%s\"",
					ranksPerNode, rs.CpusPerRank, memStr)
			} else {
				d.Add("-R \"span[ptile=%d]%s\"", ranksPerNode, memStr)
			}
		default:
			// MPI/Hybrid, free distribution: no Nodes specified, only Ranks
			d.Add("-n %d", rs.GetRanks())
			rStr := ""
			if rs.CpusPerRank > 1 {
				rStr = fmt.Sprintf("affinity[core(%d)]%s", rs.CpusPerRank, memStr)
			} else {
				rStr = strings.TrimSpace(memStr)
			}
			if rStr != "" {
				d.Add("-R \"%s\"", rStr)
			}
		}
		if rs.Gpu != nil && rs.Gpu.Count > 0 {
			n, ok := rs.GpusPerNode()
			num := strconv.Itoa(n)
			switch {
			case ok:
			case rs.Gpu.Per == model.GpuPerRank:
				num = strconv.Itoa(rs.Gpu.Count) + "/task"
			default:
				return nil, fmt.Errorf("LSF GPU jobs need the same GPUs on every node, or a number for each rank (%d GPUs, %d ranks)", rs.Gpu.Count, rs.GetRanks())
			}
			if rs.Gpu.Type != "" && rs.Gpu.Type != "gpu" {
				d.Add("-gpu \"num=%s:gmodel=%s%s\"", num, rs.Gpu.Type, lsfGpuOptions(rs.Gpu))
			} else {
				d.Add("-gpu \"num=%s%s\"", num, lsfGpuOptions(rs.Gpu))
			}
		}
		if rs.Time > 0 {
			d.Add("-W %s", formatLsfTime(rs.Time))
		}
		if rs.Exclusive {
			d.Add("-x")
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
				d.Add("-M %dMB", mLimit)
			}
		}
	}

	return d, nil
}

// lsfMemoryRequest is the value of rusage[mem=], in the terms of the site: for each task, or for each host.
//   - Tasks that LSF spreads as it likes have no known number on a host, so theirs says /task.
func lsfMemoryRequest(rs *model.ResourceSpec, isMPI bool, ranksPerNode int, perSlotMB int64, h model.Host) string {
	slots := rs.CpusPerRank
	if isMPI {
		slots = ranksPerNode
	}
	switch {
	case lsfReservesPerTask(h):
		return fmt.Sprintf("%dMB", perSlotMB)
	case rs.CpuShareMB() == 0:
		return fmt.Sprintf("%dMB", rs.GetMemPerNodeMB())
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

// parseLsfMemoryWithUnits parses an LSF rusage[mem=] or select[mem=] value to MB, rounded up. It may have a fraction.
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
	result, err := units.ParseFractionalMemoryMB(memStr, defaultUnit)
	if err != nil {
		return 0, fmt.Errorf("%w: %s", model.ErrInvalidMemoryFormat, memStr)
	}
	return result, nil
}

// lsfMemEnforcement describes how the cluster enforces -M memory limits.
type lsfMemEnforcement int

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
