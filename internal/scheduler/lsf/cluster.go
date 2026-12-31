package lsf

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/command"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// lsfHostInfo is one host of the cluster, from lshosts and bhosts.
type lsfHostInfo struct {
	cpus     int // 0 when the host does not report it, as one that is down
	memMB    int64
	gpus     []model.NodeGpu
	batch    bool   // it runs jobs, so it is not a client only
	status   string // the bhosts word, "" when not known
	free     int    // slots no job holds
	anyInUse bool   // a job or a reservation holds a slot
}

// up reports whether the host works, with jobs or without.
func (h *lsfHostInfo) up() bool {
	switch h.status {
	case "ok", "closed_Full", "closed_Excl", "closed_cu_Excl", "closed_Busy":
		return true
	}
	return false
}

// lsfQueue is one queue of bqueues -l.
type lsfQueue struct {
	name    string
	status  string // such as Open:Active, "" when not known
	maxTime time.Duration
	hosts   []string // the words of HOSTS
}

// ClusterInfo reads the hosts, their GPUs and slots, the queues and the default queue, each with one call and all at the same time.
//   - Host groups are asked for only when a queue names one.
//   - What a failed call would have told is left out, and such an answer is not remembered.
func (l *lsfClient) ClusterInfo(ctx context.Context) (*model.ClusterInfo, error) {
	if l.cachedClusterInfo != nil {
		return l.cachedClusterInfo, nil
	}

	var hostRows, gpuRows, slotRows, queueRows, paramRows string
	calls := []struct {
		what, bin string
		args      []string
		into      *string
	}{
		{"query hosts", l.lshostsBin, []string{"-w"}, &hostRows},
		{"query GPU info", l.lshostsBin, []string{"-gpu", "-w"}, &gpuRows},
		{"query host slots", l.bhostsBin, []string{"-w"}, &slotRows},
		{"query queues", l.bqueuesBin, []string{"-l"}, &queueRows},
		{"query parameters", l.bparamsBin, nil, &paramRows},
	}
	errs := make([]error, len(calls))
	var wg sync.WaitGroup
	for i, c := range calls {
		if c.bin != "" {
			wg.Go(func() { *c.into, errs[i] = askLsf(ctx, c.what, c.bin, c.args...) })
		}
	}
	wg.Wait()

	queues := parseLsfQueues(queueRows)
	var groups map[string][]string
	if l.bmgroupBin != "" && slices.ContainsFunc(queues, lsfQueue.namesGroup) {
		out, err := askLsf(ctx, "query host groups", l.bmgroupBin, "-w")
		groups, errs = parseLsfGroups(out), append(errs, err)
	}
	failed := slices.DeleteFunc(errs, func(err error) bool { return err == nil })

	hosts := parseLshosts(hostRows)
	addLsfGpus(hosts, gpuRows)
	addLsfSlots(hosts, slotRows)
	info := &model.ClusterInfo{AvailableGpus: []model.GpuInfo{}, Limits: lsfLimits(queues, hosts, groups, parseLsfDefaultQueue(paramRows))}
	for _, h := range hosts {
		info.MaxCpusPerNode = max(info.MaxCpusPerNode, h.cpus)
		info.MaxMemMBPerNode = max(info.MaxMemMBPerNode, h.memMB)
	}
	for _, q := range info.Limits {
		counts := map[string]int{}
		for _, t := range q.NodeTypes {
			for _, g := range t.Gpus {
				counts[g.Type] += g.PerNode
			}
		}
		for _, gpu := range slices.Sorted(maps.Keys(counts)) {
			info.AvailableGpus = append(info.AvailableGpus, model.GpuInfo{Type: gpu, Total: counts[gpu], Partition: q.Partition})
		}
	}

	if err := info.Check(failed); err != nil {
		return nil, err
	}
	if len(failed) == 0 {
		l.cachedClusterInfo = info
	}
	return info, nil
}

// askLsf runs an LSF query and returns what it printed.
func askLsf(ctx context.Context, what, bin string, args ...string) (string, error) {
	output, err := command.Run(ctx, "LSF", what, bin, args...)
	if err != nil {
		return "", model.NewClusterError("LSF", what, command.WithOutput(err, output))
	}
	return string(output), nil
}

// parseLshosts reads lshosts -w rows of
// "HOST_NAME type model cpuf ncpus maxmem maxswp server RESOURCES". A figure of "-" is not reported.
// https://www.ibm.com/docs/en/SSWRJV_10.1.0/lsf_command_ref/lshosts.1.html
func parseLshosts(output string) map[string]*lsfHostInfo {
	hosts := map[string]*lsfHostInfo{}
	for line := range strings.Lines(output) {
		fields := strings.Fields(line)
		if len(fields) < 8 || fields[0] == "HOST_NAME" {
			continue
		}
		h := &lsfHostInfo{batch: fields[7] == "Yes"}
		h.cpus, _ = strconv.Atoi(fields[4])
		h.memMB, _ = parseLsfHostMemoryMB(fields[5])
		hosts[fields[0]] = h
	}
	return hosts
}

// addLsfGpus reads lshosts -gpu rows of "HOST_NAME gpu_id gpu_model gpu_driver ...", one per GPU.
//   - Only the first row of a host names it. The others start with a space.
func addLsfGpus(hosts map[string]*lsfHostInfo, output string) {
	var host *lsfHostInfo
	for line := range strings.Lines(output) {
		fields := strings.Fields(line)
		if len(fields) > 0 && !strings.HasPrefix(line, " ") {
			host, fields = hosts[fields[0]], fields[1:]
		}
		if host == nil || len(fields) < 2 {
			continue
		}
		if _, err := strconv.Atoi(fields[0]); err != nil {
			continue
		}
		at := slices.IndexFunc(host.gpus, func(g model.NodeGpu) bool { return g.Type == fields[1] })
		if at < 0 {
			at, host.gpus = len(host.gpus), append(host.gpus, model.NodeGpu{Type: fields[1]})
		}
		host.gpus[at].PerNode++
	}
}

// addLsfSlots reads bhosts -w rows of "HOST_NAME STATUS JL/U MAX NJOBS RUN SSUSP USUSP RSV".
//   - Only the hosts it lists run jobs.
//   - NJOBS counts the slots that jobs and reservations hold. A host with no MAX takes any number.
func addLsfSlots(hosts map[string]*lsfHostInfo, output string) {
	rows := map[string][]string{}
	for line := range strings.Lines(output) {
		if fields := strings.Fields(line); len(fields) >= 9 && fields[0] != "HOST_NAME" {
			rows[fields[0]] = fields
		}
	}
	if len(rows) == 0 {
		return
	}
	for name, h := range hosts {
		if rows[name] == nil {
			h.batch = false
		}
	}
	for name, fields := range rows {
		h := hosts[name]
		if h == nil {
			h = &lsfHostInfo{}
			hosts[name] = h
		}
		used, _ := strconv.Atoi(fields[4])
		slots, err := strconv.Atoi(fields[3])
		if err != nil {
			slots = h.cpus
		}
		h.batch, h.status, h.anyInUse, h.free = true, fields[1], used > 0, max(slots-used, 0)
	}
}

// parseLsfGroups reads bmgroup -w rows of "GROUP_NAME HOSTS", whose hosts are words as in HOSTS of a queue.
//   - bmgroup -r opens the groups in a group too, but takes seconds when a host name does not resolve.
func parseLsfGroups(output string) map[string][]string {
	groups := map[string][]string{}
	for line := range strings.Lines(output) {
		if fields := strings.Fields(line); len(fields) > 1 && fields[0] != "GROUP_NAME" {
			groups[fields[0]] = fields[1:]
		}
	}
	return groups
}

// parseLsfDefaultQueue reads "Default Queues:  normal interactive" of bparams. A job goes to the first that it fits, so that is the default.
func parseLsfDefaultQueue(output string) string {
	for line := range strings.Lines(output) {
		if names, ok := strings.CutPrefix(strings.TrimSpace(line), "Default Queues:"); ok {
			if queues := strings.Fields(names); len(queues) > 0 {
				return queues[0]
			}
		}
	}
	return ""
}

// lsfHostWord splits a word of HOSTS: its name, "/" for a host group, and a preference such as +2 or !.
var lsfHostWord = regexp.MustCompile(`^([^/+!]+)(/?)(?:\+\d*|!)?$`)

// namesGroup reports whether HOSTS names a host group.
func (q lsfQueue) namesGroup() bool {
	return slices.ContainsFunc(q.hosts, func(word string) bool {
		m := lsfHostWord.FindStringSubmatch(word)
		return m != nil && m[2] != ""
	})
}

// serves returns the names of the hosts that run the queue's jobs, sorted.
//   - all, and others after some names, are every host that runs jobs. LSF has already taken out what ~ excludes.
//   - A group in a group is opened too.
//   - A name that is no host of this cluster is left out.
func (q lsfQueue) serves(hosts map[string]*lsfHostInfo, groups map[string][]string) []string {
	names := map[string]bool{}
	opened := map[string]bool{}
	words := slices.Clone(q.hosts)
	for len(words) > 0 {
		m := lsfHostWord.FindStringSubmatch(words[0])
		words = words[1:]
		if m == nil {
			continue
		}
		name, group := m[1], m[2] != ""
		switch {
		case group && !opened[name]:
			opened[name] = true
			words = append(words, groups[name]...)
		case group:
		case name == "all" || name == "others":
			for host, h := range hosts {
				if h.batch {
					names[host] = true
				}
			}
		case hosts[name] != nil && hosts[name].batch:
			names[name] = true
		}
	}
	return slices.Sorted(maps.Keys(names))
}

// lsfLimits describes the queues, by name, with a node type for each host.
//   - A queue is up when it takes jobs and starts them.
//   - Only a host that takes more jobs has idle CPUs. A site can set more slots than CPUs, so they are at most its CPUs.
//   - No idle GPUs are given.
func lsfLimits(queues []lsfQueue, hosts map[string]*lsfHostInfo, groups map[string][]string, defaultQueue string) []model.ResourceLimits {
	limits := make([]model.ResourceLimits, 0, len(queues))
	for _, q := range queues {
		limit := model.ResourceLimits{Partition: q.name, MaxTime: q.maxTime, Default: q.name == defaultQueue}
		open, active, known := strings.Cut(q.status, ":")
		switch {
		case !known:
		case open != "Open":
			limit.State = "closed"
		case active != "Active":
			limit.State = "inactive"
		default:
			limit.State = "up"
		}
		for _, name := range q.serves(hosts, groups) {
			t := hosts[name].nodeType()
			limit.NodeTypes = append(limit.NodeTypes, t)
			limit.Nodes++
			limit.MaxCpusPerNode = max(limit.MaxCpusPerNode, t.Cpus)
			limit.MaxMemMBPerNode = max(limit.MaxMemMBPerNode, t.MemMB)
			for _, g := range t.Gpus {
				limit.MaxGpus += g.PerNode
			}
		}
		limits = append(limits, limit)
	}
	return limits
}

func (h *lsfHostInfo) nodeType() model.NodeType {
	t := model.NodeType{Nodes: 1, Cpus: h.cpus, MemMB: h.memMB, Gpus: h.gpus}
	if h.status == "" {
		return t
	}
	up, idle, idleCpus := 0, 0, 0
	if h.up() {
		up = 1
	}
	if h.status == "ok" {
		idleCpus = min(h.free, h.cpus)
		if !h.anyInUse {
			idle = 1
		}
	}
	t.NodesUp, t.NodesIdle = &up, &idle
	if h.cpus > 0 {
		t.CpusIdle, t.CpusTotal = &idleCpus, &h.cpus
	}
	return t
}

// lsfLimitRe is one value of a bqueues -l limit row: a number, its unit, and the host a time is measured on.
var lsfLimitRe = regexp.MustCompile(`([\d.]+)(?:\s+(min|[KMGTPE]))?(?:\s+of\s+\S+)?`)

// parseLsfQueues reads the queues of bqueues -l, by name: the status, the hosts and the longest run time of each.
//   - A row of names, such as "PRIO NICE STATUS" or "CPULIMIT RUNLIMIT", is followed by a row with a value for each.
//   - What follows "DEFAULT LIMITS:" is what a job gets when it asks for nothing, so it is not a limit.
//   - MEMLIMIT and TASKLIMIT are for a task and for a job, so they say nothing about a node and are not read.
func parseLsfQueues(output string) []lsfQueue {
	var queues []lsfQueue
	var names []string
	defaults, statusAt := false, -1
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if name, ok := strings.CutPrefix(line, "QUEUE:"); ok {
			if name = strings.TrimSpace(name); name != "" {
				queues = append(queues, lsfQueue{name: name})
			}
			names, defaults, statusAt = nil, false, -1
			continue
		}
		if len(queues) == 0 {
			continue
		}
		queue := &queues[len(queues)-1]
		if hosts, ok := strings.CutPrefix(line, "HOSTS:"); ok {
			queue.hosts = strings.Fields(hosts)
			continue
		}
		if values := strings.Fields(line); statusAt >= 0 && statusAt < len(values) {
			queue.status = values[statusAt]
		}
		if statusAt = -1; strings.HasPrefix(line, "PRIO ") {
			statusAt = slices.Index(strings.Fields(line), "STATUS")
		}
		if at := slices.Index(names, "RUNLIMIT"); at >= 0 && !defaults {
			if values := lsfLimitRe.FindAllStringSubmatch(line, -1); at < len(values) && values[at][2] == "min" {
				if minutes, err := strconv.ParseFloat(values[at][1], 64); err == nil {
					queue.maxTime = time.Duration(minutes * float64(time.Minute))
				}
			}
		}
		if rest, ok := strings.CutPrefix(line, "DEFAULT LIMITS:"); ok {
			line, defaults = rest, true
		} else if rest, ok := strings.CutPrefix(line, "MAXIMUM LIMITS:"); ok {
			line, defaults = rest, false
		}
		names = strings.Fields(line)
		if slices.ContainsFunc(names, func(name string) bool { return !strings.HasSuffix(name, "LIMIT") }) {
			names = nil
		}
	}
	slices.SortFunc(queues, func(a, b lsfQueue) int { return strings.Compare(a.name, b.name) })
	return queues
}
