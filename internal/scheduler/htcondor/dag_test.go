package htcondor

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/scheduler/schedulertest"
)

// What condor_submit_dag 26.0.3 prints for a DAG it took.
const dagTaken = `Submitting job(s).
1 job(s) submitted to cluster 41.
To monitor your job(s), run: condor_watch_q -clusters 41
-----------------------------------------------------------------------
File for submitting this DAG to HTCondor           : /home/u/g/c.dag.condor.sub
Log of DAGMan debugging messages                   : /home/u/g/c.dag.dagman.out
Log of HTCondor library output                     : /home/u/g/c.dag.lib.out
Log of HTCondor library error messages             : /home/u/g/c.dag.lib.err
Log of the life of condor_dagman itself            : /home/u/g/c.dag.dagman.log

-----------------------------------------------------------------------
`

// threeJobs writes three submit files, the last job after the other two.
func threeJobs(t *testing.T) (dir string, jobs []model.WrittenNode) {
	dir = filepath.Join(t.TempDir(), "my logs")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b", "c"} {
		path := filepath.Join(dir, name+".sub")
		if err := os.WriteFile(path, []byte("queue\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, model.WrittenNode{Name: name + "/1.0", Script: path})
	}
	jobs[2].After = []string{"a/1.0", "b/1.0"}
	return dir, jobs
}

func TestGraphIsSubmittedAsOneDag(t *testing.T) {
	old := dagRefusedRoot
	dagRefusedRoot = "/nowhere/"
	t.Cleanup(func() { dagRefusedRoot = old })
	bin, calls := schedulertest.Tools(t, map[string]string{"condor_submit": "", "condor_submit_dag": "cat <<'END'\n" + dagTaken + "END\necho 'the site says hi'"})
	dir, jobs := threeJobs(t)
	var said bytes.Buffer
	id, err := newHTCondorClient(filepath.Join(bin, "condor_submit")).SubmitGraph(logging.WithWriter(t.Context(), &said), jobs)
	if err != nil || id != (model.JobID{Job: "41"}) {
		t.Fatalf("SubmitGraph = %v, %v", id, err)
	}
	if said.String() != "the site says hi\n" {
		t.Errorf("shown: %q", said.String())
	}
	dag := filepath.Join(dir, "c.dag", "c.dag")
	if got, _ := os.ReadFile(calls); !strings.Contains(string(got), "-UseDagDir -AutoRescue 0 -append getenv = True "+dag) {
		t.Errorf("called: %s", got)
	}
	want := "JOB b0 ../a.sub\nJOB b1 ../b.sub\nJOB b2 ../c.sub\nPARENT b0 b1 CHILD b2\n"
	if got, _ := os.ReadFile(dag); string(got) != want {
		t.Errorf("DAG:\n%s\nwant:\n%s", got, want)
	}
	if got, _ := os.ReadFile(jobs[0].Script); string(got) != "+CntDagJob = $(DAGManJobId)\nqueue\n" {
		t.Errorf("submit file: %q", got)
	}
}

func TestRefusedDagLeavesNoFolder(t *testing.T) {
	for name, root := range map[string]string{"by HTCondor": "/nowhere/", "for its folder": "/"} {
		old := dagRefusedRoot
		dagRefusedRoot = root
		t.Cleanup(func() { dagRefusedRoot = old })
		bin, _ := schedulertest.Tools(t, map[string]string{"condor_submit": "", "condor_submit_dag": "echo ERROR; exit 1"})
		dir, jobs := threeJobs(t)
		_, err := newHTCondorClient(filepath.Join(bin, "condor_submit")).SubmitGraph(t.Context(), jobs)
		if err == nil || errors.Is(err, errDagInTmp) != (root == "/") {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "c.dag")); err == nil {
			t.Errorf("%s: the folder of the DAG is left", name)
		}
	}
}

// Looking up a DAG gives its jobs too, those that wait or run from the queue and those that ended from the history.
func TestLookupOfADagHasItsJobs(t *testing.T) {
	noGap(t)
	ad := func(cluster, more string) string {
		return `{"ClusterId":` + cluster + `,"ProcId":0,"Owner":"'"$(id -un)"'","QDate":100,` + more + `}`
	}
	bin, _ := schedulertest.Tools(t, map[string]string{
		"condor_submit": "",
		"condor_q": `case "$*" in *"DAGManJobId == 41"*) echo '[` + ad("43", `"JobUniverse":5,"JobStatus":2`) + `]';; *) echo '[` +
			ad("41", `"JobUniverse":7,"JobStatus":2`) + `]';; esac`,
		"condor_history": `case "$*" in *"DAGManJobId == 41 -since EnteredCurrentStatus < 100"*) echo '[` + ad("42", `"JobUniverse":5,"JobStatus":4,"ExitCode":0`) + `]';; esac`,
	})
	jobs, err := newHTCondorClient(filepath.Join(bin, "condor_submit")).LookupJobs(t.Context(), []model.JobID{{Job: "41"}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, j := range jobs {
		got = append(got, j.ID.String()+" "+string(j.State))
	}
	if want := []string{"41 running", "42 success", "43 running"}; !slices.Equal(got, want) {
		t.Errorf("jobs = %q, want %q", got, want)
	}
}
