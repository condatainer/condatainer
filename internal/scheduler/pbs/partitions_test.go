package pbs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/schedulertest"
)

// pbsNodesJSON is a pbsnodes -av document of the shape PBS Pro 19.0.0 and OpenPBS 23.06.06 print.
//   - Host big has two vnodes: one with a job, and one that offers Qlist=gpuq.
//   - Host far is down, and host mine serves the queue own.
const pbsNodesJSON = `{"nodes":{
 "big":{"state":"free","pcpus":24,"jobs":["7.srv/0"],"resources_available":{"host":"big","mem":"8gb","ncpus":4},"resources_assigned":{"ncpus":1}},
 "big[0]":{"state":"free","resv":"R9.srv","resources_available":{"host":"big","mem":"8gb","ncpus":4,"ngpus":2,"Qlist":"gpuq,x"},"resources_assigned":{"ngpus":1}},
 "far":{"state":"down,offline","resources_available":{"host":"far","ncpus":16},"resources_assigned":{}},
 "excl":{"state":"job-exclusive","jobs":["8.srv/0"],"resources_available":{"host":"excl","mem":"4194304kb","ncpus":8},"resources_assigned":{"ncpus":1}},
 "mine":{"state":"free","queue":"own","resources_available":{"host":"mine","mem":"2gb","ncpus":2}}}}`

const pbsQueuesJSON = `{"Queue":{
 "work":{"queue_type":"Execution","enabled":"True","started":"True","default_chunk":{"ncpus":1,"site":"none"}},
 "gpuq":{"queue_type":"Execution","enabled":"True","started":"True","resources_max":{"walltime":"48:00:00","nodect":1},"default_chunk":{"Qlist":"gpuq"}},
 "own":{"queue_type":"Execution","enabled":"True","started":"True","hasnodes":"True"},
 "off":{"queue_type":"Execution","enabled":"False","started":"True"},
 "halted":{"queue_type":"Execution","enabled":"True","started":"False"},
 "route":{"queue_type":"Route","enabled":"True","started":"True","route_destinations":"work,own"},
 "R9":{"queue_type":"Execution","enabled":"True","started":"True"}}}`

const pbsServerJSON = `{"Server":{"srv":{"default_queue":"route","resources_max":{"walltime":"24:00:00"}}}}`

func newFakePbs(t *testing.T, nodes string) *pbsClient {
	t.Helper()
	return &pbsClient{
		pbsnodesBin: schedulertest.FakeTool(t, nodes),
		qstatBin: schedulertest.FakeTool(t, fmt.Sprintf("echo 'a note' >&2\nif [ \"$1\" = -Bf ]; then\ncat <<'E'\n%s\nE\nelse\ncat <<'E'\n%s\nE\nfi",
			pbsServerJSON, pbsQueuesJSON)),
	}
}

func TestPbsPartitions(t *testing.T) {
	pbs := newFakePbs(t, "cat <<'E'\n"+pbsNodesJSON+"\nE")
	info, err := pbs.ClusterInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	const day = 24 * time.Hour
	// Each node type is "CPUs/MB up,idle idleCPUs/total GPUs:idle".
	want := []struct {
		name, state string
		maxTime     time.Duration
		maxNodes    int
		types       string
	}{
		{"gpuq", "up", 2 * day, 1, "4/8192 1,1 4/4 2:1"},
		{"halted", "stopped", day, 0, "8/16384 1,0 7/8 2:1; 8/4096 1,0 0/8; 16/0 0,0 0/16"},
		{"off", "disabled", day, 0, "8/16384 1,0 7/8 2:1; 8/4096 1,0 0/8; 16/0 0,0 0/16"},
		{"own", "up", day, 0, "2/2048 1,1 2/2"},
		{"route", "up", day, 0, ""},
		{"work", "up", day, 0, "8/16384 1,0 7/8 2:1; 8/4096 1,0 0/8; 16/0 0,0 0/16"},
	}
	if len(info.Limits) != len(want) {
		t.Fatalf("queues = %+v, want %d without the reservation's", info.Limits, len(want))
	}
	for i, w := range want {
		l := info.Limits[i]
		var types []string
		for _, n := range l.NodeTypes {
			text := fmt.Sprintf("%d/%d %d,%d %d/%d", n.Cpus, n.MemMB, *n.NodesUp, *n.NodesIdle, *n.CpusIdle, *n.CpusTotal)
			for _, g := range n.Gpus {
				text += fmt.Sprintf(" %d:%d", g.PerNode, *g.Idle)
			}
			types = append(types, text)
		}
		if l.Partition != w.name || l.State != w.state || l.MaxTime != w.maxTime || l.MaxNodes != w.maxNodes || l.Default != (w.name == "route") {
			t.Errorf("queue = %+v, want %+v", l, w)
		}
		if got := strings.Join(types, "; "); got != w.types {
			t.Errorf("%s: node types = %q, want %q", w.name, got, w.types)
		}
	}
	for _, g := range info.AvailableGpus {
		if g.Partition == "own" || g.Partition == "route" || g.Total != 2 {
			t.Errorf("GPUs = %+v", info.AvailableGpus)
		}
	}
	if info.MaxCpusPerNode != 16 || pbs.cachedClusterInfo == nil {
		t.Errorf("largest host = %d, remembered %v; want 16 and true", info.MaxCpusPerNode, pbs.cachedClusterInfo != nil)
	}
}

func TestPbsQueuesKeepWhatTheNodesDoNotTell(t *testing.T) {
	pbs := newFakePbs(t, "exit 1")
	info, err := pbs.ClusterInfo(context.Background())
	if err != nil || len(info.Limits) == 0 {
		t.Errorf("info = %+v, %v; want the queues", info, err)
	}
	if pbs.cachedClusterInfo != nil {
		t.Error("a partial answer is remembered")
	}
}
