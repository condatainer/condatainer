package pbs

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/scheduler/directive"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// pbsDirectives are the #PBS lines of a job, without the prefix.
func pbsDirectives(job *model.JobSpec, _ model.Host) ([]string, error) {
	specs := job.Specs
	if len(specs.Control.ExcludedNodes()) > 0 {
		return nil, fmt.Errorf("%w: PBS has no directive for it; exclude no node, and leave scheduler.exclude_nodes empty", model.ErrExcludeNodesUnsupported)
	}
	var d directive.Lines

	// Write the directives not consumed by Spec or Control
	for _, flag := range specs.RemainingFlags {
		// With -z qsub does not print the ID of the job.
		if flag != "-z" {
			d.Add("%s", flag)
		}
	}
	// The job gets the whole submit environment. A script's own -v only adds.
	if !slices.Contains(specs.RemainingFlags, "-V") {
		d.Add("-V")
	}

	// Write RuntimeConfig directives
	ctrl := specs.Control
	if ctrl.JobName != "" {
		// PBS may limit job names to 15 characters; truncate if necessary to avoid qsub rejections.
		jobName := ctrl.JobName
		if len(jobName) > 15 {
			jobName = jobName[:15]
		}
		d.Add("-N %s", jobName)
	}
	// One file for both streams is -j oe. Two -o and -e of one path make the later copy replace the earlier.
	mergeOutput := ctrl.Stdout != "" && ctrl.AbsStdout() == ctrl.AbsStderr()
	if ctrl.Stdout != "" {
		d.Add("-o %s", directive.Quote(ctrl.AbsStdout()))
	}
	if mergeOutput {
		d.Add("-j oe")
	} else if ctrl.Stderr != "" {
		d.Add("-e %s", directive.Quote(ctrl.AbsStderr()))
	}
	if ctrl.Partition != "" {
		d.Add("-q %s", ctrl.Partition)
	}
	if ctrl.Account != "" {
		d.Add("-A %s", ctrl.Account)
	}

	// Write ResourceSpec directives (only when the resources parsed)
	if specs.Spec != nil {
		rs := specs.Spec
		gpusPerRank := 0
		if rs.Gpu != nil && rs.Gpu.Per == model.GpuPerRank {
			gpusPerRank = rs.Gpu.Count
		}

		// Generate select= directive when node count or the ranks per node is specified.
		if rs.RanksPerNode > 0 || rs.Nodes > 0 {
			nodes := rs.Nodes
			if nodes <= 0 {
				// Nodes unspecified: safe to default to 1 for single-rank jobs.
				// Multi-rank jobs need an explicit node count to distribute correctly.
				if rs.IsMPI() {
					return nil, fmt.Errorf("PBS needs a node count when ranks per node is set (%d ranks, no nodes)", rs.GetRanks())
				}
				nodes = 1
			}
			cpusPerRank := rs.CpusPerRank
			if cpusPerRank < 1 {
				cpusPerRank = 1
			}
			// Infer ranksPerNode when Ranks divides evenly into Nodes.
			ranksPerNode := rs.RanksPerNode
			if ranksPerNode <= 0 && rs.Ranks > 0 && nodes > 0 && rs.Ranks%nodes == 0 {
				ranksPerNode = rs.Ranks / nodes
			}

			// The last node has fewer ranks than the ranks per node of the others.
			lastFewer := (rs.Gpu == nil || rs.Gpu.Per == model.GpuPerRank) && rs.RanksPerNode > 0 && rs.Ranks > (nodes-1)*rs.RanksPerNode && rs.Ranks < nodes*rs.RanksPerNode

			// Non-uniform distribution: Ranks does not fill the nodes evenly. Two chunks.
			//   - Full nodes, then one node with the rest, when RanksPerNode or ceil(Ranks/Nodes) ranks fill the nodes exactly.
			//   - Otherwise the remainder nodes have one rank more than the others, and a node with no rank is left out.
			if rs.Ranks > 0 && nodes > 0 && (rs.Ranks%nodes != 0 || lastFewer) {
				if gpusPerRank == 0 && rs.Gpu != nil && rs.Gpu.Count > 0 {
					return nil, fmt.Errorf("PBS GPU jobs need the same ranks on every node, or a number of GPUs for each rank (%d ranks over %d nodes)", rs.Ranks, nodes)
				}
				bigTasks := (rs.Ranks + nodes - 1) / nodes
				if lastFewer {
					bigTasks = rs.RanksPerNode
				}
				bigNodes := rs.Ranks / bigTasks
				smallTasks := rs.Ranks % bigTasks
				smallNodes := nodes - bigNodes
				if smallTasks == 0 || smallNodes != 1 {
					smallTasks = rs.Ranks / nodes
					bigTasks = smallTasks + 1
					bigNodes = rs.Ranks % nodes
					smallNodes = nodes - bigNodes
				}
				memFor := func(ranks int) int64 {
					if rs.MemPerRankMB > 0 || rs.MemPerCpuMB > 0 {
						return rs.GetMemPerRankMB() * int64(ranks)
					}
					return rs.MemPerNodeMB
				}
				chunks := pbsSelectChunkBody(bigNodes, cpusPerRank*bigTasks, bigTasks, memFor(bigTasks), gpusPerRank*bigTasks, rs.SelectExtra)
				if smallTasks > 0 {
					chunks += "+" + pbsSelectChunkBody(smallNodes, cpusPerRank*smallTasks, smallTasks, memFor(smallTasks), gpusPerRank*smallTasks, rs.SelectExtra)
				}
				d.Add("-l select=%s", chunks)
			} else {
				// Uniform distribution: single-chunk select=.
				if ranksPerNode <= 0 {
					ranksPerNode = 1
				}
				// Compute mem per node using local ranksPerNode (may be inferred above).
				memMB := rs.MemPerNodeMB
				if rs.MemPerRankMB > 0 || rs.MemPerCpuMB > 0 {
					memMB = rs.GetMemPerRankMB() * int64(ranksPerNode)
				}
				// Generate resource specification: select=N:ncpus=M[:mpiprocs=P:ompthreads=C][:mem=Xmb][:ngpus=G][:extra]
				selectParts := []string{fmt.Sprintf("select=%d", nodes)}
				if rs.CpusPerRank > 0 || ranksPerNode > 1 {
					selectParts = append(selectParts, fmt.Sprintf("ncpus=%d", cpusPerRank*ranksPerNode))
				}
				if ranksPerNode > 1 {
					selectParts = append(selectParts, fmt.Sprintf("mpiprocs=%d", ranksPerNode), fmt.Sprintf("ompthreads=%d", cpusPerRank))
				}
				if memMB > 0 {
					selectParts = append(selectParts, fmt.Sprintf("mem=%dmb", memMB))
				}
				gpus, ok := rs.GpusPerNode()
				if !ok {
					return nil, fmt.Errorf("PBS GPU jobs need the same GPUs on every node (%d GPUs over %d nodes)", rs.Gpu.Count, nodes)
				}
				if gpus > 0 {
					selectParts = append(selectParts, fmt.Sprintf("ngpus=%d", gpus))
				}
				if rs.SelectExtra != "" {
					selectParts = append(selectParts, rs.SelectExtra)
				}
				d.Add("-l %s", strings.Join(selectParts, ":"))
			}
		} else {
			// RanksPerNode=0 and Nodes=0: either an unparsed multi-chunk job
			// (non-uniform CpusPerRank/MemPerCpu across chunks), or a single-rank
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
				if ranks := rs.GetRanks(); ranks > 1 {
					if gpusPerRank == 0 && rs.Gpu != nil && rs.Gpu.Count > 0 {
						return nil, fmt.Errorf("PBS GPU jobs need a node count, or a number of GPUs for each rank (%d ranks, no nodes)", ranks)
					}
					cpusPerRank := max(rs.CpusPerRank, 1)
					d.Add("-l select=%s", pbsSelectChunkBody(ranks, cpusPerRank, 1, rs.GetMemPerRankMB(), gpusPerRank, rs.SelectExtra))
				} else {
					// One rank (Ranks=0 or 1): default to select=1.
					cpusPerRank := rs.CpusPerRank
					if cpusPerRank < 1 {
						cpusPerRank = 1
					}
					memMB := rs.GetMemPerRankMB()
					selectParts := []string{"select=1"}
					if cpusPerRank > 1 {
						selectParts = append(selectParts, fmt.Sprintf("ncpus=%d", cpusPerRank))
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
					d.Add("-l %s", strings.Join(selectParts, ":"))
				}
			}
		}

		if rs.Time > 0 {
			d.Add("-l walltime=%s", units.FormatHMS(rs.Time))
		}
		hasPlace := slices.ContainsFunc(specs.RemainingFlags, func(flag string) bool {
			return strings.HasPrefix(flag, "-l ") && strings.Contains(flag, "place=")
		})
		if rs.Exclusive && !hasPlace {
			d.Add("-l place=excl")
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
		d.Add("-m %s", mailOpts)
	}
	if ctrl.MailUser != "" {
		d.Add("-M %s", ctrl.MailUser)
	}

	// Array directive. PBS refuses a range of one task, which is submitted as a plain job.
	if job.Array != nil && job.Array.Count > 1 {
		d.Add("-J %s", job.Array.Range())
	}

	return d, nil
}

// pbsSelectChunkBody builds the body of a single PBS select chunk (without the "select=" prefix).
// Format: N[:ncpus=M][:mpiprocs=P:ompthreads=M/P][:mem=Xmb][:extra]
func pbsSelectChunkBody(count, ncpus, mpiprocs int, memMB int64, ngpus int, extra string) string {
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
	if ngpus > 0 {
		parts = append(parts, fmt.Sprintf("ngpus=%d", ngpus))
	}
	if extra != "" {
		parts = append(parts, extra)
	}
	return strings.Join(parts, ":")
}

// pbsMemoryRe is a PBS size: a whole number, a multiple and b for bytes or w for words.
var pbsMemoryRe = regexp.MustCompile(`^([0-9]+)([kmgtp]?)([bw]?)$`)

// parsePbsMemory reads a PBS size such as "8gb", "300m", "30mw" or "1048576" in KB, rounded up.
//   - A number without a unit is bytes. A word is 8 bytes.
func parsePbsMemory(memStr string) (int64, error) {
	m := pbsMemoryRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(memStr)))
	if m == nil {
		return 0, fmt.Errorf("%w: %s", model.ErrInvalidMemoryFormat, memStr)
	}
	value, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %s", model.ErrInvalidMemoryFormat, memStr)
	}
	if m[3] == "w" {
		value *= 8
	}
	if m[2] == "" {
		return (value + 1023) / 1024, nil
	}
	return value << (10 * strings.Index("kmgtp", m[2])), nil
}
