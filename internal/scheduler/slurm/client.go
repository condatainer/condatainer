package slurm

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/command"
	"github.com/condatainer/condatainer/internal/scheduler/directive"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// slurmClient is the Client of SLURM.
type slurmClient struct {
	sbatchBin         string
	sinfoCommand      string
	srunCommand       string
	jobIDRe           *regexp.Regexp
	cachedClusterInfo *model.ClusterInfo
}

// newSlurmClient runs SLURM through its commands, from the absolute path of sbatch.
func newSlurmClient(binPath string) *slurmClient {
	sinfoCmd := command.Sibling(binPath, "sinfo")

	return &slurmClient{
		sbatchBin:    binPath,
		sinfoCommand: sinfoCmd,
		srunCommand:  command.Sibling(binPath, "srun"),
		jobIDRe:      regexp.MustCompile(`Submitted batch job (\d+)`),
	}
}

// JobExecCommand returns the srun prefix that starts a step inside a running job.
func (s *slurmClient) JobExecCommand(jobID string) ([]string, error) {
	if s.srunCommand == "" {
		return nil, fmt.Errorf("%w: srun not found", model.ErrExecUnsupported)
	}
	return []string{s.srunCommand, "--jobid", jobID, "--overlap", "--nodes=1", "--ntasks=1"}, nil
}

func (s *slurmClient) Kind() *model.Kind { return Kind }

func (s *slurmClient) Bin() string { return s.sbatchBin }

// Version returns the SLURM version string, or "" on failure.
func (s *slurmClient) Version(ctx context.Context) string {
	version, err := s.getSlurmVersion(ctx)
	if err != nil {
		return ""
	}
	return version
}

// getSlurmVersion attempts to get the SLURM version
func (s *slurmClient) getSlurmVersion(ctx context.Context) (string, error) {
	output, err := command.Run(ctx, "SLURM", "get-version", s.sbatchBin, "--version")
	if err != nil {
		return "", err
	}

	// Parse version from output like "slurm 23.02.6"
	versionStr := strings.TrimSpace(string(output))
	parts := strings.Fields(versionStr)
	if len(parts) >= 2 {
		return parts[1], nil
	}

	return versionStr, nil
}

// buildSlurmDepFlag returns the --dependency flag string for sbatch, or "" if deps is empty.
// Format: --dependency=afterok:ID1:ID2,afternotok:ID3,afterany:ID4
func buildSlurmDepFlag(deps []model.Dependency) string {
	var parts []string
	for _, dep := range deps {
		if len(dep.JobIDs) > 0 {
			parts = append(parts, dep.Type+":"+strings.Join(dep.JobIDs, ":"))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "--dependency=" + strings.Join(parts, ",")
}

// slurmExportArg reads the --export directive of a generated script, to repeat
// it on the sbatch command line: there it wins over SBATCH_EXPORT, which a
// directive in the script does not. "" when the script has none.
func slurmExportArg(scriptPath string) string {
	lines, err := directive.ReadLines(scriptPath)
	if err != nil {
		return ""
	}
	for _, line := range lines {
		if rest, ok := strings.CutPrefix(line, "#SBATCH "+slurmExportFlag+"="); ok {
			return slurmExportFlag + "=" + rest
		}
	}
	return ""
}

func buildSlurmSubmitArgs(deps []model.Dependency, scriptPath string) []string {
	args := append(slurmShellArgs(scriptPath), scriptPath)
	if export := slurmExportArg(scriptPath); export != "" {
		args = append([]string{export}, args...)
	}
	if flag := buildSlurmDepFlag(deps); flag != "" {
		args = append([]string{flag, "--kill-on-invalid-dep=yes"}, args...)
	}
	return args
}

func (s *slurmClient) Submit(ctx context.Context, scriptPath string, deps []model.Dependency) (model.JobID, error) {
	if err := Kind.CheckDependencies(deps); err != nil {
		return model.JobID{}, err
	}
	args := buildSlurmSubmitArgs(deps, scriptPath)

	// Execute sbatch
	output, err := command.RunEnv(ctx, command.EnvWithout(slurmReadGpus()...), "SLURM", "submit", s.sbatchBin, args...)
	if err != nil {
		return model.JobID{}, model.NewSubmissionError("SLURM", filepath.Base(scriptPath), string(output), err)
	}

	// Parse job ID from output
	if m := s.jobIDRe.FindStringSubmatch(string(output)); m != nil {
		command.ShowSiteText(ctx, output, slurmUsualRe)
		return model.JobID{Job: m[1]}, nil
	}
	if m := slurmParsableRe.FindAllStringSubmatch(string(output), -1); len(m) == 1 {
		command.ShowSiteText(ctx, output, slurmParsableRe)
		return model.JobID{Job: m[0][1]}, nil
	}
	return model.JobID{}, model.JobIDUnknown(output)
}

// slurmUsualRe matches the line that sbatch prints for every job.
var slurmUsualRe = regexp.MustCompile(`^Submitted batch job \d+( on cluster \S+)?$`)

// slurmParsableRe matches the line that sbatch prints for a script with --parsable, the ID and maybe the cluster: "123;name".
var slurmParsableRe = regexp.MustCompile(`(?m)^(\d+)(?:;\S+)?[ \t\r]*$`)

// ClusterInfo retrieves SLURM cluster configuration. A failed sinfo call is returned and not cached.
func (s *slurmClient) ClusterInfo(ctx context.Context) (*model.ClusterInfo, error) {
	if s.cachedClusterInfo != nil {
		return s.cachedClusterInfo, nil
	}

	info := &model.ClusterInfo{
		AvailableGpus: make([]model.GpuInfo, 0),
		Limits:        make([]model.ResourceLimits, 0),
	}

	if s.sinfoCommand != "" {
		limits, gpus, err := s.getPartitions(ctx)
		if err != nil {
			return nil, err
		}
		info.Limits = limits
		info.AvailableGpus = gpus
	}

	s.cachedClusterInfo = info
	return info, nil
}

// getPartitions queries SLURM for every partition's state, time limits, node shape and GPUs in one sinfo call.
// It never passes -N, which lists a row per node per partition and is far slower on a large cluster.
func (s *slurmClient) getPartitions(ctx context.Context) ([]model.ResourceLimits, []model.GpuInfo, error) {
	// %P=partition (* marks the default) %a=state %l=max time %s=job size
	// %c=CPUs/node %m=mem/node(MB) %G=GRES %F=nodes and %C=CPUs allocated/idle/other/total
	output, err := command.RunEnv(ctx, slurmToolEnv("SINFO_", false), "SLURM", "query-partitions", s.sinfoCommand, "-e", "-o", sinfoPartitionFormat, "--noheader")
	if err != nil {
		return nil, nil, model.NewClusterError("SLURM", "query partitions", command.WithOutput(err, output))
	}
	limits, gpus := parseSinfoPartitions(string(output))
	s.addIdleGpus(ctx, limits)
	return limits, gpus, nil
}

// sinfoPartitionFormat has no %T, which would split a partition into a row per node state.
// It is used with -e, so a row holds only nodes that agree on every column.
const sinfoPartitionFormat = "%P|%a|%l|%s|%c|%m|%G|%F|%C"

// parseSinfoPartitions reads the rows of sinfoPartitionFormat, in the order sinfo prints them.
//   - A partition has several rows when its nodes differ in CPUs, memory or GRES. Rows that agree on
//     CPUs, memory and GRES are one node type. Their nodes add up. A socket suffix such as "(S:0-3)" is ignored.
//   - The node column is "allocated/idle/other/total", or a plain total. Nodes that are allocated or idle
//     are up and take jobs. The rest are down, drained or in another state that takes none.
//   - The CPU column has the same shape. Its idle and total figures are reported only when it does.
//   - A trailing "+" on CPUs or memory marks the smallest value of a row that groups unequal nodes.
//   - The per-node figures and the node count of a partition are the largest and the sum over its
//     node types.
func parseSinfoPartitions(output string) ([]model.ResourceLimits, []model.GpuInfo) {
	var limits []model.ResourceLimits
	limitIdx := make(map[string]int)
	typeIdx := make(map[string]int) // key = partition, CPUs, memory and GPUs; the index in the node types of the partition

	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		f := strings.Split(line, "|")
		if len(f) < 8 {
			continue
		}
		name := strings.TrimSpace(f[0])
		isDefault := strings.HasSuffix(name, "*")
		name = strings.TrimSuffix(name, "*")

		i, ok := limitIdx[name]
		if !ok {
			limits = append(limits, model.ResourceLimits{
				Partition:     name,
				State:         strings.ToLower(strings.TrimSpace(f[1])),
				Default:       isDefault,
				MaxTime:       parseSlurmTime(f[2]),
				TimeUnlimited: strings.EqualFold(strings.TrimSpace(f[2]), "infinite"),
				MaxNodes:      parseSlurmMaxNodes(f[3]),
			})
			i = len(limits) - 1
			limitIdx[name] = i
		}
		l := &limits[i]

		cpuText, cpuLower := splitLowerBound(f[4])
		cpus, _ := strconv.Atoi(cpuText)
		memText, memLower := splitLowerBound(f[5])
		memMB, _ := directive.ParseMemoryMB(memText)
		nodes, nodesUp, nodesIdle := parseSlurmNodeCounts(f[7])
		var cpusIdle, cpusTotal *int
		if len(f) > 8 {
			cpusIdle, cpusTotal = parseSlurmCpuCounts(f[8])
		}
		gpus := parseSlurmGres(f[6])

		key := name + "|" + strconv.Itoa(cpus) + "|" + strconv.FormatInt(memMB, 10) + "|" + model.GpuKey(gpus)
		j, ok := typeIdx[key]
		if !ok {
			l.NodeTypes = append(l.NodeTypes, model.NodeType{Cpus: cpus, MemMB: memMB, Gpus: gpus})
			j = len(l.NodeTypes) - 1
			typeIdx[key] = j
		}
		t := &l.NodeTypes[j]
		t.Nodes += nodes
		t.NodesUp = model.AddReported(t.NodesUp, nodesUp)
		t.NodesIdle = model.AddReported(t.NodesIdle, nodesIdle)
		t.CpusIdle = model.AddReported(t.CpusIdle, cpusIdle)
		t.CpusTotal = model.AddReported(t.CpusTotal, cpusTotal)
		t.CpusLowerBound = t.CpusLowerBound || cpuLower
		t.MemLowerBound = t.MemLowerBound || memLower
	}

	var gpus []model.GpuInfo
	gpuIdx := make(map[string]int) // key = "partition:gpuType"
	for i := range limits {
		l := &limits[i]
		for _, t := range l.NodeTypes {
			l.Nodes += t.Nodes
			l.MaxCpusPerNode = max(l.MaxCpusPerNode, t.Cpus)
			l.MaxMemMBPerNode = max(l.MaxMemMBPerNode, t.MemMB)
			l.CpusLowerBound = l.CpusLowerBound || t.CpusLowerBound
			l.MemLowerBound = l.MemLowerBound || t.MemLowerBound
			for _, g := range t.Gpus {
				key := l.Partition + ":" + g.Type
				k, ok := gpuIdx[key]
				if !ok {
					gpus = append(gpus, model.GpuInfo{Type: g.Type, Partition: l.Partition})
					k = len(gpus) - 1
					gpuIdx[key] = k
				}
				gpus[k].Total += g.PerNode * t.Nodes
				l.MaxGpus += g.PerNode * t.Nodes
			}
		}
	}
	return limits, gpus
}

// parseSlurmNodeCounts reads the node column of sinfoPartitionFormat. It returns the total, the nodes
// that are allocated or idle, and the nodes that are idle. The last two are nil when the column is a plain total.
func parseSlurmNodeCounts(s string) (total int, up, idle *int) {
	parts := strings.Split(strings.TrimSpace(s), "/")
	if len(parts) != 4 {
		total, _ = strconv.Atoi(parts[0])
		return total, nil, nil
	}
	allocated, _ := strconv.Atoi(parts[0])
	n, _ := strconv.Atoi(parts[1])
	total, _ = strconv.Atoi(parts[3])
	upNodes := allocated + n
	return total, &upNodes, &n
}

// parseSlurmCpuCounts reads the CPU column of sinfoPartitionFormat, "allocated/idle/other/total".
// It returns the idle and the total CPUs, or nil for both when the column has another shape.
func parseSlurmCpuCounts(s string) (idle, total *int) {
	parts := strings.Split(strings.TrimSpace(s), "/")
	if len(parts) != 4 {
		return nil, nil
	}
	i, errIdle := strconv.Atoi(parts[1])
	t, errTotal := strconv.Atoi(parts[3])
	if errIdle != nil || errTotal != nil {
		return nil, nil
	}
	return &i, &t
}

// parseSlurmGres reads the GPUs of a sinfo GRES column, such as
// "gpu:nvidia_h100:8(S:0-3),gpu:nvidia_a100:4". A GPU with no type is "gpu", and other GRES are skipped.
func parseSlurmGres(gres string) []model.NodeGpu {
	var gpus []model.NodeGpu
	for _, entry := range splitGres(strings.TrimSpace(gres)) {
		if !strings.HasPrefix(entry, "gpu:") {
			continue
		}
		entry = strings.TrimPrefix(entry, "gpu:")
		if idx := strings.Index(entry, "("); idx > 0 {
			entry = entry[:idx]
		}

		gpuType := "gpu"
		count := 0
		if strings.Contains(entry, ":") {
			parts := strings.Split(entry, ":")
			gpuType = parts[0]
			count, _ = strconv.Atoi(parts[len(parts)-1])
		} else {
			count, _ = strconv.Atoi(entry)
		}
		if count > 0 {
			gpus = append(gpus, model.NodeGpu{Type: gpuType, PerNode: count})
		}
	}
	return gpus
}

// splitLowerBound drops the trailing "+" of a sinfo figure and reports whether it was there.
func splitLowerBound(s string) (string, bool) {
	s = strings.TrimSpace(s)
	trimmed := strings.TrimSuffix(s, "+")
	return trimmed, trimmed != s
}

// parseSlurmMaxNodes reads sinfo's job size, "min-max" or one number, and returns the maximum.
// 0 means "infinite" or unreadable.
func parseSlurmMaxNodes(s string) int {
	s = strings.TrimSpace(s)
	if _, after, found := strings.Cut(s, "-"); found {
		s = after
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// parseSlurmTime reads a SLURM time as readSlurmTime does. "infinite" and anything unreadable give 0.
func parseSlurmTime(s string) time.Duration {
	d, _ := readSlurmTime(s)
	return d
}
