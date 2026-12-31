package cmd

import (
	"os"
	"sort"

	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var schedulerPartitionsCmd = &cobra.Command{
	SilenceUsage: true, // Runtime errors should not show usage
	Use:          "partitions",
	Args:         cobra.NoArgs,
	Short:        "List the partitions a job can be sent to",
	Long: `List the partitions, also called queues, that a job can be sent to.

A partition has a row for each type of node in it.
Nodes of one type have the same CPUs and GPUs, and about the same memory.
A * after the name marks the default partition.

Columns:
- NODES and IDLECPUS are idle over total, such as 3/20.
- CPUS, MEM and GPUS are what one node has.
- MAXTIME and MAXNODES are the most that one job can use.
- AVAIL is the state of the partition. Only --all shows it.

In a cell:
- A + means that some nodes have more.
- h100:4 (6) is 4 GPUs on each node, and 6 idle ones in total.
- In MAXTIME, inf is no limit. A - is not reported.

A node that runs any job is not idle. Its free CPUs still count in IDLECPUS.`,
	Example: `  condatainer scheduler partitions
  condatainer scheduler partitions --gpu
  condatainer scheduler partitions --host  # From inside a container`,
	RunE: runSchedulerPartitions,
}

func init() {
	jsonFlag(schedulerPartitionsCmd.Flags(), &schedulerPartitionsJSON)
	schedulerPartitionsCmd.Flags().Bool("cpu", false, "Show only partitions without GPUs")
	schedulerPartitionsCmd.Flags().Bool("gpu", false, "Show only partitions with GPUs")
	schedulerPartitionsCmd.Flags().Bool("all", false, "Also show partitions that are not up, last")
	schedulerPartitionsCmd.MarkFlagsMutuallyExclusive("cpu", "gpu")
	addHostFlags(schedulerPartitionsCmd.Flags())
}

// selectPartitions applies --cpu and --gpu, drops the partitions that are not up unless all is set, and puts them last,
// each group in the scheduler's order. It also returns the GPU types of each partition.
func selectPartitions(info *model.ClusterInfo, cpuOnly, gpuOnly, all bool) ([]model.ResourceLimits, map[string][]model.GpuInfo) {
	gpusByPartition := make(map[string][]model.GpuInfo)
	for _, gpu := range info.AvailableGpus {
		name := scheduler.PartitionName(gpu.Partition)
		gpusByPartition[name] = append(gpusByPartition[name], gpu)
	}

	var shown []model.ResourceLimits
	for _, limit := range info.Limits {
		hasGpu := len(gpusByPartition[scheduler.PartitionName(limit.Partition)]) > 0
		for _, t := range limit.NodeTypes {
			hasGpu = hasGpu || len(t.Gpus) > 0
		}
		if (cpuOnly && hasGpu) || (gpuOnly && !hasGpu) || (!all && !limit.IsUp()) {
			continue
		}
		shown = append(shown, limit)
	}
	sort.SliceStable(shown, func(i, j int) bool { return shown[i].IsUp() && !shown[j].IsUp() })
	return shown, gpusByPartition
}

// partitionRecord describes a partition for the JSON document.
func partitionRecord(l model.ResourceLimits, fallbackGpus []model.GpuInfo) report.Partition {
	p := report.Partition{
		Name:          scheduler.PartitionName(l.Partition),
		State:         l.State,
		Default:       l.Default,
		MaxNodes:      l.MaxNodes,
		MaxTimeS:      int64(l.MaxTime.Seconds()),
		TimeUnlimited: l.TimeUnlimited,
		NodeTypes:     report.List[report.NodeType]{},
	}
	for _, t := range scheduler.PartitionNodeTypes(l, fallbackGpus) {
		rec := report.NodeType{
			Nodes: t.Nodes, NodesUp: t.NodesUp, NodesIdle: t.NodesIdle, CpusIdle: t.CpusIdle, CpusTotal: t.CpusTotal,
			Cpus: t.Cpus, MemMB: t.MemMB,
			CpusLowerBound: t.CpusLowerBound, MemLowerBound: t.MemLowerBound,
			Gpus: report.List[report.NodeGpu]{},
		}
		for _, g := range t.Gpus {
			rec.Gpus = append(rec.Gpus, report.NodeGpu{Type: g.Type, PerNode: g.PerNode, Idle: g.Idle})
		}
		p.NodeTypes = append(p.NodeTypes, rec)
	}
	return p
}

func runSchedulerPartitions(cmd *cobra.Command, args []string) error {
	if done, err := runOnHostIfAsked(cmd, args); done {
		return err
	}
	cpuOnly, _ := cmd.Flags().GetBool("cpu")
	gpuOnly, _ := cmd.Flags().GetBool("gpu")
	all, _ := cmd.Flags().GetBool("all")

	doc := &report.Partitions{Scheduler: schedulerRecord(nil, ""), Partitions: report.List[report.Partition]{}, Problems: report.List[report.Problem]{}}
	sched, err := lookupQueryScheduler()
	var info *model.ClusterInfo
	if err == nil {
		doc.Scheduler = schedulerRecord(sched, "")
		info, err = sched.ClusterInfo(cmd.Context())
	}
	if err != nil {
		doc.Problems = problemList([]string{err.Error()})
		return writeFailure(schedulerPartitionsJSON, err, func() error { return report.Write(cmd.OutOrStdout(), doc) })
	}
	if info == nil {
		info = &model.ClusterInfo{}
	}

	if schedulerPartitionsJSON {
		if len(info.Limits) == 0 {
			doc.Problems = append(doc.Problems, report.Problem{Message: "this scheduler reported no partitions"})
		}
		shown, gpus := selectPartitions(info, cpuOnly, gpuOnly, true)
		for _, limit := range shown {
			doc.Partitions = append(doc.Partitions, partitionRecord(limit, gpus[scheduler.PartitionName(limit.Partition)]))
		}
		return report.Write(cmd.OutOrStdout(), doc)
	}

	if len(info.Limits) == 0 {
		utils.PrintWarning("This scheduler reported no partitions")
		return nil
	}
	shown, gpus := selectPartitions(info, cpuOnly, gpuOnly, all)
	if len(shown) == 0 {
		what := "partitions"
		switch {
		case gpuOnly:
			what = "GPU partitions"
		case cpuOnly:
			what = "CPU-only partitions"
		}
		if rest, _ := selectPartitions(info, cpuOnly, gpuOnly, true); len(rest) > 0 {
			utils.PrintMessage("No %s are up. --all lists the rest", what)
		} else {
			utils.PrintMessage("This cluster has no %s", what)
		}
		return nil
	}

	scheduler.WritePartitionTable(os.Stdout, shown, gpus, all)
	return nil
}
