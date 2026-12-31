package jobscript

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils/units"
)

func TestLogHeaderRowsKeepTheirOrder(t *testing.T) {
	var out strings.Builder
	writeJobHeader(&out, "$ID", nil, nil, []model.HeaderRow{{Name: "Target", Value: "t"}, {Name: "Build Type", Value: "b"}, {Name: "Empty", Value: ""}}, []model.HeaderRow{{Name: "Array Index", Value: "$I"}, {Name: "Array Args", Value: "$A"}})
	last := -1
	for _, row := range []string{"Target:", "Build Type:", "Array Index:", "Array Args:"} {
		at := strings.Index(out.String(), row)
		if at <= last {
			t.Errorf("%s is out of order:\n%s", row, out.String())
		}
		last = at
	}
	if strings.Contains(out.String(), "Empty") {
		t.Error("a row with no value is printed")
	}
}

func TestWriteJobHeaderReplacesHome(t *testing.T) {
	t.Cleanup(func(prev string) func() { return func() { JobHome = prev } }(JobHome))

	JobHome = ""
	var plain bytes.Buffer
	writeJobHeader(&plain, "$ID", nil, nil, nil, nil)
	if strings.Contains(plain.String(), "HOME") {
		t.Errorf("header mentions HOME with no home_override:\n%s", plain.String())
	}

	JobHome = "/scratch/u/home"
	var out bytes.Buffer
	writeJobHeader(&out, "$ID", nil, nil, nil, nil)
	for _, want := range []string{
		`export CNT_REAL_HOME="${CNT_REAL_HOME:-${HOME:-}}"`,
		`export HOME='/scratch/u/home'`,
		`mkdir -p "$HOME"`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("header lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Index(out.String(), "export HOME=") > strings.Index(out.String(), "_START_TIME") {
		t.Error("HOME is replaced after the job body starts")
	}
}

func TestWriteJobHeaderNodeLines(t *testing.T) {
	single := &model.ScriptSpecs{Spec: &model.ResourceSpec{Nodes: 1, RanksPerNode: 1, CpusPerRank: 2}}
	mpi := &model.ScriptSpecs{Spec: &model.ResourceSpec{Nodes: 2, RanksPerNode: 4, CpusPerRank: 2}}
	free := &model.ScriptSpecs{Spec: &model.ResourceSpec{Ranks: 8, CpusPerRank: 2}} // the scheduler chooses the nodes
	for _, c := range []struct {
		name        string
		specs       *model.ScriptSpecs
		node, nodes bool
	}{{"single task", single, true, false}, {"no resource spec", nil, true, false}, {"mpi", mpi, false, true}, {"mpi with no node count", free, false, false}} {
		var out bytes.Buffer
		writeJobHeader(&out, "$ID", c.specs, nil, nil, nil)
		if got := strings.Contains(out.String(), "Node:       "); got != c.node {
			t.Errorf("%s: node line = %v, want %v\n%s", c.name, got, c.node, out.String())
		}
		if got := strings.Contains(out.String(), "Nodes:      "); got != c.nodes {
			t.Errorf("%s: nodes line = %v, want %v\n%s", c.name, got, c.nodes, out.String())
		}
	}
}

// A unique job file never replaces one that exists; any other job file does.
func TestWriteScriptFileUnique(t *testing.T) {
	path := filepath.Join(t.TempDir(), "job.sbatch")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeScriptFile(path, []byte("new"), true); !errors.Is(err, os.ErrExist) {
		t.Errorf("unique create of a taken path: err = %v, want os.ErrExist", err)
	}
	if err := writeScriptFile(path, []byte("new"), false); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "new" {
		t.Errorf("a write that is not unique leaves %q", got)
	}
}

// The Elapsed line of a job log writes a time as units.FormatTimeDetail does: HH:MM:SS under a day, D-HH:MM:SS from a day.
func TestJobFooterTimeMatchesTimeDetail(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	var header strings.Builder
	writeJobHeader(&header, "$JOB", nil, units.FormatTimeDetail, nil, nil)
	var definition string
	for _, line := range strings.Split(header.String(), "\n") {
		if strings.HasPrefix(line, "_format_time()") {
			definition = line
		}
	}
	if definition == "" {
		t.Fatal("the job header does not define _format_time")
	}
	for _, seconds := range []int{0, 5, 59, 3599, 3600, 86399, 86400, 86401, 90061, 168 * 3600, 30*86400 + 5*3600 + 6} {
		out, err := exec.Command(bash, "-c", definition+"\n_format_time "+strconv.Itoa(seconds)).Output()
		if err != nil {
			t.Fatalf("%d seconds: %v", seconds, err)
		}
		if want := units.FormatTimeDetail(time.Duration(seconds) * time.Second); string(out) != want {
			t.Errorf("_format_time %d = %q, want %q", seconds, out, want)
		}
	}
}

func TestWriteJobHeaderProxyStartShowsItsError(t *testing.T) {
	var out strings.Builder
	writeJobHeader(&out, "$ID", &model.ScriptSpecs{ProxyVia: "login1"}, nil, nil, nil)
	var line string
	for l := range strings.SplitSeq(out.String(), "\n") {
		if strings.Contains(l, "proxy start") {
			line = l
		}
	}
	if !strings.HasSuffix(line, " proxy start --via login1 || true") {
		t.Errorf("proxy line = %q, want a start that keeps its stderr and never fails the job", line)
	}
}
