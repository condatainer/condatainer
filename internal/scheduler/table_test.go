package scheduler

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/fatih/color"
)

func TestPartitionTable(t *testing.T) {
	limits := []model.ResourceLimits{
		{Partition: "cpubase_interac", State: "up", MaxTime: 8 * time.Hour, Nodes: 702, MaxCpusPerNode: 192, MaxMemMBPerNode: 766000,
			NodeTypes: []model.NodeType{{Nodes: 702, Cpus: 192, MemMB: 766000}}},
		{Partition: "cpubackfill", State: "up", Default: true, MaxTime: 24 * time.Hour, Nodes: 709,
			NodeTypes: []model.NodeType{{Nodes: 709, Cpus: 192, MemMB: 766000, MemLowerBound: true}}},
		{Partition: "gpubase_bynode_b4", State: "up", MaxTime: 72 * time.Hour,
			NodeTypes: []model.NodeType{
				{Nodes: 6, Cpus: 112, MemMB: 2048000, Gpus: []model.NodeGpu{{Type: "h100", PerNode: 8}}},
				{Nodes: 5, Cpus: 112, MemMB: 2048000, Gpus: []model.NodeGpu{
					{Type: "nvidia_h100_80gb_hbm3_3g.40gb", PerNode: 8}, {Type: "nvidia_h100_80gb_hbm3_1g.10gb", PerNode: 16}}},
				{Nodes: 4, Cpus: 96, MemMB: 507000, Gpus: []model.NodeGpu{{Type: "mi300a", PerNode: 4}}},
			}},
		{Partition: "retired", State: "down", MaxTime: time.Hour, MaxNodes: 4, Nodes: 3, NodeTypes: []model.NodeType{{Nodes: 3, Cpus: 8, MemMB: 1000}}},
	}
	limits[2].Nodes = 15

	var out bytes.Buffer
	WritePartitionTable(&out, limits, nil, true)

	want := `PARTITION          AVAIL  NODES  CPUS    MEM   MAXTIME  MAXNODES  GPUS
cpubase_interac    up       702   192   748G  08:00:00         -  -
cpubackfill*       up       709   192  748G+  24:00:00         -  -
gpubase_bynode_b4  up         6   112  2000G  72:00:00         -  h100:8
                              5   112  2000G                      nvidia_h100_80gb_hbm3_3g.40gb:8
                                                                  nvidia_h100_80gb_hbm3_1g.10gb:16
                              4    96   495G                      mi300a:4
retired            down       3     8  1000M  01:00:00         4  -
`
	if got := stripColor(out.String()); got != want {
		t.Errorf("table mismatch\ngot:\n%s\nwant:\n%s", got, want)
	}
}

// Node types whose memory is within 10% share a row, at the smallest size with a +.
func TestPartitionTableMergesMemoryClasses(t *testing.T) {
	gpu := []model.NodeGpu{{Type: "t4", PerNode: 2}}
	limits := []model.ResourceLimits{
		{Partition: "a", State: "up", NodeTypes: []model.NodeType{
			{Nodes: 1, Cpus: 64, MemMB: 524072},
			{Nodes: 1, Cpus: 64, MemMB: 523547},
			{Nodes: 203, Cpus: 192, MemMB: 766000},
			{Nodes: 10, Cpus: 192, MemMB: 6144000},
			{Nodes: 2, Cpus: 64, MemMB: 524072, Gpus: gpu},
			{Nodes: 2, Cpus: 64, MemMB: 524072},
		}},
	}
	var out bytes.Buffer
	WritePartitionTable(&out, limits, nil, true)
	want := `PARTITION  AVAIL  NODES  CPUS    MEM  MAXTIME  GPUS
a          up         4    64  511G+        -  -
                    203   192   748G           -
                     10   192  6000G           -
                      2    64   512G           t4:2
`
	if got := stripColor(out.String()); got != want {
		t.Errorf("table mismatch\ngot:\n%s\nwant:\n%s", got, want)
	}
}

// Without avail the table has no AVAIL column, and a down partition is not marked.
func TestPartitionTableWithoutAvail(t *testing.T) {
	limits := []model.ResourceLimits{
		{Partition: "a", State: "up", MaxTime: time.Hour, NodeTypes: []model.NodeType{{Nodes: 2, Cpus: 8, MemMB: 16384}}},
		{Partition: "b", State: "down", TimeUnlimited: true, NodeTypes: []model.NodeType{{Nodes: 2, Cpus: 8, MemMB: 16384}}},
	}
	var out bytes.Buffer
	WritePartitionTable(&out, limits, nil, false)
	want := `PARTITION  NODES  CPUS  MEM   MAXTIME  GPUS
a              2     8  16G  01:00:00  -
b              2     8  16G       inf  -
`
	if got := out.String(); got != want {
		t.Errorf("table mismatch\ngot:\n%s\nwant:\n%s", got, want)
	}
	if strings.Contains(out.String(), "\x1b[") {
		t.Errorf("a column that is not shown was coloured:\n%q", out.String())
	}
}

// A table whose partitions have no node cap leaves the MAXNODES column out.
// An unlimited time is "inf", and a time the scheduler does not report is "-".
func TestPartitionTableWithoutNodeCap(t *testing.T) {
	limits := []model.ResourceLimits{
		{Partition: "a", State: "up", MaxTime: time.Hour, NodeTypes: []model.NodeType{{Nodes: 2, Cpus: 8, MemMB: 16384}}},
		{Partition: "b", State: "up", TimeUnlimited: true, NodeTypes: []model.NodeType{{Nodes: 2, Cpus: 8, MemMB: 16384}}},
		{Partition: "c", State: "up", NodeTypes: []model.NodeType{{Nodes: 2, Cpus: 8, MemMB: 16384}}},
	}
	var out bytes.Buffer
	WritePartitionTable(&out, limits, nil, true)
	want := `PARTITION  AVAIL  NODES  CPUS  MEM   MAXTIME  GPUS
a          up         2     8  16G  01:00:00  -
b          up         2     8  16G       inf  -
c          up         2     8  16G         -  -
`
	if got := stripColor(out.String()); got != want {
		t.Errorf("table mismatch\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestPartitionTableIdleFigures(t *testing.T) {
	n := func(v int) *int { return &v }
	limits := []model.ResourceLimits{
		{Partition: "a", State: "up", NodeTypes: []model.NodeType{
			{Nodes: 20, NodesIdle: n(3), Cpus: 64, CpusIdle: n(412), CpusTotal: n(1280), MemMB: 262144},
			{Nodes: 4, NodesIdle: n(0), Cpus: 32, CpusIdle: n(0), CpusTotal: n(128), MemMB: 524288},
		}},
		{Partition: "b", State: "up", NodeTypes: []model.NodeType{{Nodes: 2, Cpus: 8, MemMB: 16384}}},
	}
	var out bytes.Buffer
	WritePartitionTable(&out, limits, nil, true)
	want := `PARTITION  AVAIL  NODES  IDLECPUS  CPUS   MEM  MAXTIME  GPUS
a          up      3/20  412/1280    64  256G        -  -
                    0/4     0/128    32  512G           -
b          up         2         -     8   16G        -  -
`
	if got := stripColor(out.String()); got != want {
		t.Errorf("table mismatch\ngot:\n%s\nwant:\n%s", got, want)
	}
}

// A scheduler that reports no idle figures keeps plain NODES and has no IDLECPUS.
func TestPartitionTableWithoutIdleFigures(t *testing.T) {
	limits := []model.ResourceLimits{{Partition: "a", State: "up", NodeTypes: []model.NodeType{{Nodes: 2, Cpus: 8, MemMB: 16384}}}}
	var out bytes.Buffer
	WritePartitionTable(&out, limits, nil, true)
	want := `PARTITION  AVAIL  NODES  CPUS  MEM  MAXTIME  GPUS
a          up         2     8  16G        -  -
`
	if got := stripColor(out.String()); got != want {
		t.Errorf("table mismatch\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestPartitionTableShowsIdleGpus(t *testing.T) {
	n := func(v int) *int { return &v }
	limits := []model.ResourceLimits{
		{Partition: "g", State: "up", NodeTypes: []model.NodeType{
			{Nodes: 4, Cpus: 112, MemMB: 2048000, Gpus: []model.NodeGpu{{Type: "h100", PerNode: 8, Idle: n(6)}}},
			{Nodes: 2, Cpus: 96, MemMB: 507000, Gpus: []model.NodeGpu{{Type: "mig3", PerNode: 8, Idle: n(0)}, {Type: "mig1", PerNode: 16}}},
		}},
	}
	var out bytes.Buffer
	WritePartitionTable(&out, limits, nil, true)
	got := stripColor(out.String())
	for _, want := range []string{"GPUS (idle)\n", "h100:8 (6)\n", "mig3:8 (0)\n", "mig1:16\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("table lacks %q:\n%s", want, got)
		}
	}
}

// Joining node types adds their idle GPUs, and leaves the exact types the JSON reports unchanged.
func TestMergeMemoryClassesSumsIdleGpusWithoutChangingItsInput(t *testing.T) {
	n := func(v int) *int { return &v }
	types := []model.NodeType{
		{Nodes: 1, Cpus: 64, MemMB: 524072, Gpus: []model.NodeGpu{{Type: "t4", PerNode: 2, Idle: n(1)}}},
		{Nodes: 1, Cpus: 64, MemMB: 523547, Gpus: []model.NodeGpu{{Type: "t4", PerNode: 2, Idle: n(2)}}},
		{Nodes: 1, Cpus: 64, MemMB: 524000, Gpus: []model.NodeGpu{{Type: "t4", PerNode: 2}}},
	}
	merged := mergeMemoryClasses(types)
	if len(merged) != 1 || merged[0].Gpus[0].Idle == nil || *merged[0].Gpus[0].Idle != 3 {
		t.Fatalf("merged = %+v, want one type with 3 idle", merged)
	}
	if *types[0].Gpus[0].Idle != 1 || *types[1].Gpus[0].Idle != 2 || types[2].Gpus[0].Idle != nil {
		t.Errorf("the input changed: %+v", types)
	}
}

var colorRe = regexp.MustCompile("\x1b\\[[0-9;]*m")

func stripColor(s string) string { return colorRe.ReplaceAllString(s, "") }

func TestPartitionRowsWithoutNodeTypes(t *testing.T) {
	l := model.ResourceLimits{Partition: "q1", Nodes: 0, MaxCpusPerNode: 32, MaxMemMBPerNode: 65536}
	rows := partitionRows(l, []model.GpuInfo{{Type: "v100", Total: 4}})
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1: %v", len(rows), rows)
	}
	want := []string{"q1", "-", "-", "-", "32", "64G", "-", "-", "v100"}
	for i, w := range want {
		if rows[0][i] != w {
			t.Errorf("column %s = %q, want %q", partitionColumns[i], rows[0][i], w)
		}
	}
}

func jobTableText(jobs []model.JobInfo, width int) string {
	var b bytes.Buffer
	WriteJobTable(&b, jobs, width)
	return b.String()
}

func sampleJobs() []model.JobInfo {
	return []model.JobInfo{
		{ID: model.JobID{Job: "245070"}, Name: "step04_star", State: model.JobRunning, Cpus: 16, MemMB: 72 * 1024, Elapsed: 72 * time.Minute, TimeLimit: 24 * time.Hour,
			NodeList: []string{"cpu-node-1"}, NodeCount: 1},
		{ID: model.JobID{Job: "245071"}, Name: "step04_star", State: model.JobPending, Cpus: 16, MemMB: 72 * 1024, TimeLimit: 24 * time.Hour, Reason: "Dependency",
			DependsOn: []model.JobDependency{{Type: "afterok", JobID: "245069", Failed: true}}},
		{ID: model.JobID{Job: "245073"}, Name: "step05_count", State: model.JobPending, Cpus: 4, MemMB: 16 * 1024, TimeLimit: 4 * time.Hour, Reason: "Dependency",
			DependsOn: []model.JobDependency{{Type: "afterok", JobID: "245070"}}},
		{ID: model.JobID{Job: "245080"}, Name: "step05_count", State: model.JobRunning, Cpus: 4, MemMB: 16 * 1024, TimeLimit: 4 * time.Hour,
			Tasks: &model.ArrayTasks{Running: []model.JobID{{Job: "245080", Task: "245080_1"}, {Job: "245080", Task: "245080_2"}, {Job: "245080", Task: "245080_3"}}, Pending: []model.JobID{{Job: "245080", Task: "245080_4"}, {Job: "245080", Task: "245080_5"}}}},
	}
}

func TestJobTable(t *testing.T) {
	got := jobTableText(sampleJobs(), 100)
	want := `JOBID   NAME          STATE    CPUS  MEM  TIME               NODE        NOTE
245070  step04_star   running    16  72G  01:12:00/24:00:00  cpu-node-1
245071  step04_star   pending    16  72G  24:00:00           -           dep failed 245069
245073  step05_count  pending     4  16G  04:00:00           -           after 245070
245080  step05_count  running     4  16G  04:00:00           -           3 running, 2 pending
`
	if got != want {
		t.Errorf("table:\n%s\nwant:\n%s", got, want)
	}
}

func TestJobTableShowsGPUsOnlyWhenAJobHasOne(t *testing.T) {
	jobs := sampleJobs()
	if strings.Contains(jobTableText(jobs, 100), "GPUS") {
		t.Error("no job has a GPU, so the column must be hidden")
	}
	jobs[0].Gpus = []model.JobGpu{{Type: "h100", Count: 1}}
	got := jobTableText(jobs, 100)
	if !strings.Contains(got, "GPUS") || !strings.Contains(got, "h100:1") {
		t.Errorf("a GPU job must show the column:\n%s", got)
	}
}

func TestJobTableWithNoJobsIsTheHeader(t *testing.T) {
	got := jobTableText(nil, 100)
	if strings.Count(got, "\n") != 1 || !strings.HasPrefix(got, "JOBID") {
		t.Errorf("got %q, want the header only", got)
	}
}

func TestJobTableCutsNameAndNoteToFit(t *testing.T) {
	jobs := []model.JobInfo{{ID: model.JobID{Job: "1"}, Name: strings.Repeat("n", 60), State: model.JobPending, Reason: strings.Repeat("r", 40), Cpus: 1, MemMB: 1024, TimeLimit: time.Hour}}
	for _, line := range strings.Split(strings.TrimRight(jobTableText(jobs, 80), "\n"), "\n") {
		if n := len([]rune(line)); n > 80 {
			t.Errorf("line is %d wide, want at most 80: %q", n, line)
		}
	}
	got := jobTableText(jobs, 80)
	if !strings.Contains(got, "…") {
		t.Errorf("a cut value ends in …:\n%s", got)
	}
}

func TestJobTableKeepsAShortNoteWhole(t *testing.T) {
	jobs := []model.JobInfo{{ID: model.JobID{Job: "1"}, Name: strings.Repeat("n", 90), State: model.JobPending, Reason: "Priority", Cpus: 1, MemMB: 1024, TimeLimit: time.Hour}}
	got := jobTableText(jobs, 80)
	if !strings.Contains(got, "Priority") {
		t.Errorf("the long name takes the cut, not the short note:\n%s", got)
	}
}

func TestJobNode(t *testing.T) {
	tests := []struct {
		name string
		job  model.JobInfo
		want string
	}{
		{"one node, domain cut", model.JobInfo{State: model.JobRunning, NodeList: []string{"node03.example.org"}}, "node03"},
		{"several nodes", model.JobInfo{State: model.JobRunning, NodeList: []string{"c161", "c162"}}, "2 nodes"},
		{"one long name is whole", model.JobInfo{State: model.JobRunning, NodeList: []string{strings.Repeat("x", 40)}}, strings.Repeat("x", 40)},
		{"list cut by the scheduler", model.JobInfo{State: model.JobRunning, NodeCount: 60}, "60 nodes"},
		{"pending", model.JobInfo{State: model.JobPending}, "-"},
		{"an ended job keeps its node", model.JobInfo{State: model.JobSuccess, NodeList: []string{"c1.example.org"}}, "c1"},
		{"never had a node", model.JobInfo{State: model.JobCancelled}, "-"},
		{"array", model.JobInfo{State: model.JobRunning, Tasks: &model.ArrayTasks{}, NodeList: []string{"c1"}}, "-"},
	}
	for _, tt := range tests {
		if got := jobNode(tt.job); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestJobTime(t *testing.T) {
	tests := []struct {
		name string
		job  model.JobInfo
		want string
	}{
		{"pending shows the limit", model.JobInfo{State: model.JobPending, TimeLimit: 24 * time.Hour}, "24:00:00"},
		{"running shows elapsed over limit", model.JobInfo{State: model.JobRunning, Elapsed: 3*time.Hour + 10*time.Minute + 59*time.Second, TimeLimit: 12 * time.Hour}, "03:10:59/12:00:00"},
		{"hours do not wrap", model.JobInfo{State: model.JobPending, TimeLimit: 72 * time.Hour}, "72:00:00"},
		{"unlimited", model.JobInfo{State: model.JobRunning, Elapsed: time.Hour, TimeUnlimited: true}, "01:00:00/inf"},
		{"not set", model.JobInfo{State: model.JobPending}, "-"},
		{"an ended job shows its elapsed time", model.JobInfo{State: model.JobSuccess, Elapsed: 48*time.Minute + 6*time.Second, TimeLimit: time.Hour}, "00:48:06"},
		{"an ended job that never ran", model.JobInfo{State: model.JobCancelled, TimeLimit: time.Hour}, "-"},
		{"an array shows its limit only", model.JobInfo{State: model.JobRunning, Elapsed: time.Hour, TimeLimit: 4 * time.Hour, Tasks: &model.ArrayTasks{}}, "04:00:00"},
	}
	for _, tt := range tests {
		if got := jobTime(tt.job); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestJobNote(t *testing.T) {
	tests := []struct {
		name string
		job  model.JobInfo
		want string
	}{
		{"reason", model.JobInfo{State: model.JobPending, Reason: "QOSMaxJobsPerUserLimit"}, "QOSMaxJobsPerUserLimit"},
		{"running has no note", model.JobInfo{State: model.JobRunning, Reason: "None"}, ""},
		{"held", model.JobInfo{State: model.JobHeld, Reason: "JobHeldUser", DependsOn: []model.JobDependency{{Type: "afterok", JobID: "5"}}}, "JobHeldUser"},
		{"held with a failed parent", model.JobInfo{State: model.JobHeld, Reason: "JobHeldUser", DependsOn: []model.JobDependency{{Type: "afterok", JobID: "5", Failed: true}}}, "dep failed 5"},
		{"suspended", model.JobInfo{State: model.JobSuspended}, ""},
		{"afterok", model.JobInfo{State: model.JobPending, DependsOn: []model.JobDependency{{Type: "afterok", JobID: "5"}}}, "after 5"},
		{"afternotok", model.JobInfo{State: model.JobPending, DependsOn: []model.JobDependency{{Type: "afternotok", JobID: "5"}}}, "afternotok 5"},
		{"afterany", model.JobInfo{State: model.JobPending, DependsOn: []model.JobDependency{{Type: "afterany", JobID: "5"}}}, "afterany 5"},
		{"singleton", model.JobInfo{State: model.JobPending, DependsOn: []model.JobDependency{{Type: "singleton"}}}, "singleton"},
		{"two open parents", model.JobInfo{State: model.JobPending, DependsOn: []model.JobDependency{{Type: "afterok", JobID: "5"}, {Type: "afterok", JobID: "6"}}}, "after 5 +1"},
		{"a failed parent comes first", model.JobInfo{State: model.JobPending, DependsOn: []model.JobDependency{{Type: "afterok", JobID: "5"}, {Type: "afterok", JobID: "6", Failed: true}}}, "dep failed 6"},
		{"met dependency leaves the reason", model.JobInfo{State: model.JobPending, Reason: "Priority", DependsOn: []model.JobDependency{{Type: "afterok", JobID: "5", Satisfied: true}}}, "Priority"},
		{"array with only running tasks", model.JobInfo{State: model.JobRunning, Tasks: &model.ArrayTasks{Running: []model.JobID{{Job: "1", Task: "1_1"}}}}, "1 running"},
		{"failed with an exit code", model.JobInfo{State: model.JobFailed, Failure: model.FailureNonzeroExit, ExitCode: intp(3)}, "exit 3"},
		{"ended by a signal", model.JobInfo{State: model.JobFailed, Failure: model.FailureNonzeroExit, ExitSignal: intp(11)}, "signal 11"},
		{"failed, and only the scheduler's words say why", model.JobInfo{State: model.JobFailed, Reason: "no such file"}, "no such file"},
		{"failed by the scheduler", model.JobInfo{State: model.JobFailed, Failure: model.FailureOutOfMemory}, "out_of_memory"},
		{"cancelled child of a failed parent", model.JobInfo{State: model.JobCancelled, DependsOn: []model.JobDependency{{Type: "afterok", JobID: "5", Failed: true}}}, "dep failed 5"},
		{"success", model.JobInfo{State: model.JobSuccess, Reason: "None"}, ""},
		{"ended array", model.JobInfo{State: model.JobFailed, Tasks: &model.ArrayTasks{Success: []model.JobID{{Job: "a"}, {Job: "b"}}, Failed: []model.JobID{{Job: "c"}}}}, "2 success, 1 failed"},
		{"fixed ranks per node", model.JobInfo{State: model.JobRunning, NodeCount: 2, Ranks: 8, RanksPerNode: 4, CpusPerRank: 2}, "2n x 4r x 2c"},
		{"ranks the scheduler placed", model.JobInfo{State: model.JobRunning, NodeCount: 2, Ranks: 8, CpusPerRank: 2}, "8r x 2c"},
		{"layout comes before the reason", model.JobInfo{State: model.JobPending, Reason: "Resources", NodeCount: 2, Ranks: 8, RanksPerNode: 4, CpusPerRank: 2}, "2n x 4r x 2c, Resources"},
		{"a job of one rank has no layout", model.JobInfo{State: model.JobRunning, NodeCount: 2, Ranks: 0}, ""},
		{"an array has no layout", model.JobInfo{State: model.JobRunning, Ranks: 4, Tasks: &model.ArrayTasks{Running: []model.JobID{{Job: "a"}}}}, "1 running"},
		{"array with only pending tasks", model.JobInfo{State: model.JobPending, Tasks: &model.ArrayTasks{Pending: []model.JobID{{Job: "1", Task: "1_1"}, {Job: "1", Task: "1_2"}}}}, "2 pending"},
		{"array waiting on a parent", model.JobInfo{State: model.JobPending, Tasks: &model.ArrayTasks{Pending: []model.JobID{{Job: "2", Task: "2_1"}, {Job: "2", Task: "2_2"}}},
			DependsOn: []model.JobDependency{{Type: "afterok", JobID: "1_*"}}}, "2 pending, after 1_*"},
		{"array whose parent is met", model.JobInfo{State: model.JobPending, Tasks: &model.ArrayTasks{Pending: []model.JobID{{Job: "2", Task: "2_1"}}},
			DependsOn: []model.JobDependency{{Type: "afterok", JobID: "1_*", Satisfied: true}}}, "1 pending"},
	}
	for _, tt := range tests {
		if got := jobNote(tt.job); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestJobTableColoursOnlyAFailedState(t *testing.T) {
	was := color.NoColor
	t.Cleanup(func() { color.NoColor = was })
	jobs := []model.JobInfo{{ID: model.JobID{Job: "1"}, State: model.JobFailed}, {ID: model.JobID{Job: "2"}, State: model.JobCancelled}, {ID: model.JobID{Job: "3"}, State: model.JobSuccess}}

	color.NoColor = false
	lines := strings.Split(strings.TrimRight(jobTableText(jobs, 100), "\n"), "\n")
	for i, want := range []bool{true, false, false} {
		if got := strings.Contains(lines[i+1], "\x1b["); got != want {
			t.Errorf("job %d coloured = %v, want %v", i+1, got, want)
		}
	}
	color.NoColor = true
	if strings.Contains(jobTableText(jobs, 100), "\x1b[") {
		t.Error("no colour is written when colour is off")
	}
}

func intp(n int) *int { return &n }

func TestJobTableCutsNameAndNoteNoLowerThanTheMinimum(t *testing.T) {
	jobs := []model.JobInfo{{ID: model.JobID{Job: "1"}, Name: strings.Repeat("n", 40), State: model.JobPending, Reason: strings.Repeat("r", 40), Cpus: 1, MemMB: 1024, TimeLimit: time.Hour}}
	got := jobTableText(jobs, 10)
	if !strings.Contains(got, strings.Repeat("n", minFlexWidth-1)+"…") || !strings.Contains(got, strings.Repeat("r", minFlexWidth-1)+"…") {
		t.Errorf("a narrow terminal keeps %d columns for the name and the note:\n%s", minFlexWidth, got)
	}
}

func TestJobTableCutsALongNodeNameOnlyWhenTheTableDoesNotFit(t *testing.T) {
	job := model.JobInfo{ID: model.JobID{Job: "1"}, Name: "n", State: model.JobRunning, Cpus: 1, MemMB: 1024, TimeLimit: time.Hour,
		NodeList: []string{strings.Repeat("x", 30)}}
	if got := jobTableText([]model.JobInfo{job}, 100); !strings.Contains(got, strings.Repeat("x", 30)) {
		t.Errorf("a wide terminal shows the whole node name:\n%s", got)
	}
	got := jobTableText([]model.JobInfo{job}, 10)
	if !strings.Contains(got, strings.Repeat("x", minNodeWidth-1)+"…") {
		t.Errorf("a narrow terminal keeps %d columns for the node:\n%s", minNodeWidth, got)
	}
}

func TestJobTableWithNoWidthCutsNothing(t *testing.T) {
	job := model.JobInfo{ID: model.JobID{Job: "1"}, Name: strings.Repeat("n", 90), State: model.JobPending, Reason: strings.Repeat("r", 90),
		Cpus: 1, MemMB: 1024, TimeLimit: time.Hour}
	got := jobTableText([]model.JobInfo{job}, 0)
	if strings.Contains(got, "…") || !strings.Contains(got, strings.Repeat("n", 90)) || !strings.Contains(got, strings.Repeat("r", 90)) {
		t.Errorf("a table with no width limit shows every value whole:\n%s", got)
	}
}
