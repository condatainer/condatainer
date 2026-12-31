package lsf

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/scheduler/schedulertest"
)

func TestParseLsfQueues(t *testing.T) {
	const out = `
QUEUE: all
  -- No description provided.

DEFAULT LIMITS: RUNLIMIT                
 90.0 min

MAXIMUM LIMITS: CPULIMIT                
 60.0 min of head
 RUNLIMIT                
 240.0 min
 TASKLIMIT               
 1 2 8

 FILELIMIT DATALIMIT STACKLIMIT CORELIMIT MEMLIMIT SWAPLIMIT PROCESSLIMIT THREADLIMIT
  20000 K    19.5 G       2 G    19.5 G     3.9 G    48.8 G       5            9      

SCHEDULING PARAMETERS
---------------------------------------------------------------

QUEUE: one-row
MAXIMUM LIMITS:
 CPULIMIT                RUNLIMIT
 20.0 min of hostA       1440.0 min of hostA

QUEUE: default-only
DEFAULT LIMITS: RUNLIMIT
 10.0 min

QUEUE: free
`
	got := parseLsfQueues(out)
	want := map[string]time.Duration{"all": 4 * time.Hour, "one-row": 24 * time.Hour, "default-only": 0, "free": 0}
	if len(got) != len(want) {
		t.Errorf("read %d queues, want %d", len(got), len(want))
	}
	for _, q := range got {
		if limit, ok := want[q.name]; !ok || q.maxTime != limit {
			t.Errorf("%s = %+v, want a run time of %s", q.name, q, limit)
		}
	}
}

// Output of LSF 10.1.0.15, with the CPUs of node2, the client-only host and a group that holds itself made up.
const (
	lshostsRows = `HOST_NAME                       type       model  cpuf ncpus maxmem maxswp server RESOURCES
head                          X86_64 Intel_Platinum  15.0    12  31.1G      -    Yes (mg)
node2                         X86_64 Intel_Platinum  15.0    64 251.6G      -    Yes (mg)
full                          X86_64 Intel_Platinum  15.0    12  31.1G      -    Yes (mg)
login                         X86_64 Intel_Platinum  15.0   128  31.1G      -     No (mg)
gone                      UNKNOWN_AUTO_DETECT UNKNOWN_AUTO_DETECT   1.0     -      -      -    Yes (mg)
`
	bhostsRows = `HOST_NAME          STATUS          JL/U    MAX  NJOBS    RUN  SSUSP  USUSP    RSV 
gone               unavail         -      1      0      0      0      0      0
full               closed_Full     -     12     12     12      0      0      0
head               ok              -     24      5      5      0      0      0
node2              closed_Adm      -     64      0      0      0      0      0
`
	bmgroupRows = `GROUP_NAME    HOSTS                     
ga           head 
gboth        node2 ga/ gboth/ 
gall         all 
`
	bparamsRows = "Default Queues:  normal interactive\nMBD_SLEEP_TIME used for calculations:  10 seconds\n"
	gpuRows     = `HOST_NAME   gpu_id       gpu_model   gpu_driver   gpu_factor      numa_id       vendor          mig
node2            0         TeslaT4    590.48.01          7.5            0       Nvidia            N
                 1         TeslaT4    590.48.01          7.5            1       Nvidia            N
                 2       NVIDIAA40    590.48.01          8.6            1       Nvidia            N
head             0         TeslaT4    590.48.01          7.5            0       Nvidia            N
`
)

// lsfTools is a cluster whose queues have the given HOSTS, each with a status after a comma where it is not Open:Active.
func lsfTools(t *testing.T, hosts map[string]string) *lsfClient {
	t.Helper()
	print := func(text string) string { return schedulertest.FakeTool(t, "cat <<'EOF'\n"+text+"EOF\n") }
	var queues strings.Builder
	for name, spec := range hosts {
		names, status, ok := strings.Cut(spec, ",")
		if !ok {
			status = "Open:Active"
		}
		fmt.Fprintf(&queues, `
QUEUE: %s
  -- made up

PARAMETERS/STATISTICS
PRIO NICE STATUS          MAX JL/U JL/P JL/H NJOBS  PEND   RUN SSUSP USUSP  RSV PJOBS 
 20    0  %-15s  -    -    -    -     0     0     0     0     0    0     0
Interval for a host to accept two jobs is 0 seconds

USERS: all  
HOSTS:  %s 

-------------------------------------------------------------------------------
`, name, status, names)
	}
	return &lsfClient{
		lshostsBin: schedulertest.FakeTool(t, "if [ \"$1\" = -gpu ]; then cat <<'EOF'\n"+gpuRows+"EOF\nelse cat <<'EOF'\n"+lshostsRows+"EOF\nfi\n"),
		bhostsBin:  print(bhostsRows), bmgroupBin: print(bmgroupRows), bqueuesBin: print(queues.String()), bparamsBin: print(bparamsRows),
	}
}

// describe names the nodes of a queue by CPUs, with the idle CPUs and the GPUs of each.
func describe(l model.ResourceLimits) string {
	var nodes []string
	for _, t := range l.NodeTypes {
		text := fmt.Sprint(t.Cpus)
		if t.CpusIdle != nil {
			text += fmt.Sprintf(" idle %d up %d", *t.CpusIdle, *t.NodesUp)
		}
		if len(t.Gpus) > 0 {
			text += " " + model.GpuKey(t.Gpus)
		}
		nodes = append(nodes, text)
	}
	return strings.Join(nodes, ", ")
}

// A queue has the hosts its HOSTS names, however they are written.
func TestLsfQueueHasItsOwnHosts(t *testing.T) {
	const (
		full  = "12 idle 0 up 1"
		gone  = "0"
		head  = "12 idle 12 up 1 TeslaT4:1"
		node2 = "64 idle 0 up 0 TeslaT4:2,NVIDIAA40:1"
		every = full + ", " + gone + ", " + head + ", " + node2
	)
	hosts := map[string]string{
		"normal": "all", "one": "head", "two": "node2+2 head+1", "others": "head+1 others", "exclusive": "head!",
		"group": "ga/", "group-pref": "ga/+3 node2", "groups": "gboth/", "group-all": "gall/",
		"client": "login head", "remote": "all@elsewhere", "none": "",
	}
	want := map[string]string{
		"normal": every, "one": head, "two": head + ", " + node2, "others": every, "exclusive": head,
		"group": head, "group-pref": head + ", " + node2, "groups": head + ", " + node2, "group-all": every,
		"client": head, "remote": "", "none": "",
	}
	info, err := lsfTools(t, hosts).ClusterInfo(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Limits) != len(hosts) {
		t.Errorf("%d queues, want %d", len(info.Limits), len(hosts))
	}
	for _, l := range info.Limits {
		if got := describe(l); got != want[l.Partition] {
			t.Errorf("%s (%s) has %q, want %q", l.Partition, hosts[l.Partition], got, want[l.Partition])
		}
		if l.Default != (l.Partition == "normal") || l.State != "up" {
			t.Errorf("%s: default = %v, state = %q", l.Partition, l.Default, l.State)
		}
		if l.Partition == "one" && (l.Nodes != 1 || l.MaxCpusPerNode != 12 || l.MaxGpus != 1) {
			t.Errorf("one = %+v, want the figures of its host alone", l)
		}
	}
}

func TestLsfQueueState(t *testing.T) {
	info, err := lsfTools(t, map[string]string{"a": "all", "b": "all,Closed:Active", "c": "all,Open:Inact_Adm", "d": "all,Closed:Inact_Win"}).ClusterInfo(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"up", "closed", "inactive", "closed"} {
		if got := info.Limits[i].State; got != want {
			t.Errorf("%s = %q, want %q", info.Limits[i].Partition, got, want)
		}
	}
}

// Host groups are asked for only when a queue names one, and a queue whose group is not known has no figures.
func TestLsfAsksForGroupsOnlyWhenNamed(t *testing.T) {
	down := schedulertest.FakeTool(t, "echo 'the controller timed out' >&2; exit 1")
	for hosts, asked := range map[string]bool{"head node2+1": false, "ga/": true} {
		lsf := lsfTools(t, map[string]string{"q": hosts})
		lsf.bmgroupBin = down
		info, err := lsf.ClusterInfo(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		// An answer with a failed call is not remembered.
		if (lsf.cachedClusterInfo == nil) != asked || (info.Limits[0].Nodes == 0) != asked {
			t.Errorf("%s: %+v", hosts, info.Limits[0])
		}
	}
}

// Without bhosts the hosts keep their size, and nothing is said of what is idle.
func TestLsfHostsWithoutTheirSlots(t *testing.T) {
	lsf := lsfTools(t, map[string]string{"q": "all"})
	lsf.bhostsBin = ""
	info, err := lsf.ClusterInfo(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := describe(info.Limits[0]), "12, 0, 12 TeslaT4:1, 64 TeslaT4:2,NVIDIAA40:1"; got != want {
		t.Errorf("hosts = %q, want %q", got, want)
	}
}

// A cluster that does not answer says why.
func TestLsfQueryFailureReportsTheToolsMessage(t *testing.T) {
	down := schedulertest.FakeTool(t, "echo 'the controller timed out' >&2; exit 1")
	lsf := &lsfClient{lshostsBin: down, bhostsBin: down, bqueuesBin: down, bparamsBin: down}
	if _, err := lsf.ClusterInfo(context.Background()); err == nil || !strings.Contains(err.Error(), "the controller timed out") {
		t.Errorf("error = %v, want the tool's message", err)
	}
}

// A cluster without GPUs prints one sentence.
func TestLsfWithoutGpus(t *testing.T) {
	hosts := parseLshosts(lshostsRows)
	addLsfGpus(hosts, "lshosts: Waiting for LIM to collect GPU resource usage values or no hosts with GPU devices are detected.\n")
	for name, h := range hosts {
		if len(h.gpus) != 0 {
			t.Errorf("%s has %+v", name, h.gpus)
		}
	}
}
