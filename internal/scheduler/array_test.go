package scheduler

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/model"
)

func TestSlurmArrayJobScriptGeneration(t *testing.T) {
	tmpDir := t.TempDir()

	inputFile := filepath.Join(tmpDir, "input.txt")
	os.WriteFile(inputFile, []byte("sampleA\nsampleB extra_arg\nsampleC\n"), 0644)

	jobSpec := &model.JobSpec{
		Name:    "testjob_20260226",
		Command: "condatainer run myscript.sh",
		Specs: &model.ScriptSpecs{
			Spec:    &model.ResourceSpec{CpusPerRank: 4, MemPerNodeMB: 8192, Time: time.Hour, Nodes: 1, RanksPerNode: 1},
			Control: model.RuntimeConfig{JobName: "testjob"},
		},
		Array: &model.ArraySpec{
			InputFile: inputFile,
			Count:     3,
			Limit:     2,
		},
	}

	scriptPath, err := writeScript(model.SchedulerSLURM, jobSpec, tmpDir)
	if err != nil {
		t.Fatalf("writeScript failed: %v", err)
	}
	data, _ := os.ReadFile(scriptPath)
	script := string(data)

	checks := []struct{ label, want string }{
		{"array directive", "#SBATCH --array=1-3%2"},
		{"output to /dev/null", "#SBATCH --output=/dev/null"},
		{"error to /dev/null", "#SBATCH --error=/dev/null"},
		{"ARRAY_IDX assignment", "_ARRAY_IDX=$SLURM_ARRAY_TASK_ID"},
		{"sed extraction", "sed -n \"${_ARRAY_IDX}p\" " + inputFile},
		{"ARRAY_ARGS export", "export ARRAY_ARGS"},
		{"tag sanitization", `tr -cs '[:alnum:]_-' '_' | cut -c1-40`},
		{"tag trailing strip", "_ARRAY_TAG=${_ARRAY_TAG%_}"},
		{"combined exec redirect", "exec &>"},
		{"array job ID in header", "SLURM_ARRAY_JOB_ID"},
		{"array index in metadata", "SLURM_ARRAY_TASK_ID"},
	}

	for _, c := range checks {
		if !strings.Contains(script, c.want) {
			t.Errorf("[%s] missing %q\nScript:\n%s", c.label, c.want, script)
		}
	}

	// Verify non-array behavior is unchanged
	jobSpecPlain := &model.JobSpec{
		Name:    "plainjob",
		Command: "condatainer run plain.sh",
		Specs: &model.ScriptSpecs{
			Spec:    &model.ResourceSpec{CpusPerRank: 2, MemPerNodeMB: 4096, Time: 30 * time.Minute, Nodes: 1, RanksPerNode: 1},
			Control: model.RuntimeConfig{JobName: "plainjob"},
		},
	}
	plainPath, err := writeScript(model.SchedulerSLURM, jobSpecPlain, tmpDir)
	if err != nil {
		t.Fatalf("plain writeScript failed: %v", err)
	}
	plainData, _ := os.ReadFile(plainPath)
	plain := string(plainData)
	if strings.Contains(plain, "#SBATCH --array") {
		t.Error("plain job should not contain --array directive")
	}
	if strings.Contains(plain, "--output=/dev/null") {
		t.Error("plain job should not have /dev/null output")
	}
	if !strings.Contains(plain, "plainjob.log") {
		t.Error("plain job should have named log file")
	}
}

// HTCondor reads the wrapper script when each task starts, so a task that removed it would fail the later ones.
func TestHTCondorArrayKeepsItsScriptAndLimit(t *testing.T) {
	for _, c := range []struct {
		name         string
		array        *model.ArraySpec
		limit, erase bool
	}{
		{"one job", nil, false, true},
		{"array", &model.ArraySpec{InputFile: "in.txt", Count: 9}, false, false},
		{"array with a limit", &model.ArraySpec{InputFile: "in.txt", Count: 9, Limit: 4}, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			sub, err := writeScript(model.SchedulerHTCondor, &model.JobSpec{Name: "j", Command: "true", Specs: &model.ScriptSpecs{}, Array: c.array}, dir)
			if err != nil {
				t.Fatal(err)
			}
			submit, _ := os.ReadFile(sub)
			script, _ := os.ReadFile(filepath.Join(dir, "j.sh"))
			if got := strings.Contains(string(submit), "max_materialize = 4\nqueue 9\n"); got != c.limit {
				t.Errorf("limit written = %v, want %v:\n%s", got, c.limit, submit)
			}
			if got := strings.Contains(string(script), "rm -f "); got != c.erase {
				t.Errorf("script removes itself = %v, want %v", got, c.erase)
			}
			if !strings.HasSuffix(string(script), "exit $_EXIT_CODE\n") {
				t.Errorf("script does not end with the exit code:\n%s", script)
			}
		})
	}
}

func TestPbsArrayRange(t *testing.T) {
	for _, c := range []struct {
		array model.ArraySpec
		want  string // the -J line, "" for none
	}{
		{model.ArraySpec{InputFile: "in.txt", Count: 5}, "#PBS -J 1-5\n"},
		{model.ArraySpec{InputFile: "in.txt", Count: 5, Limit: 2}, "#PBS -J 1-5%2\n"},
		{model.ArraySpec{InputFile: "in.txt", Count: 1, Limit: 2}, ""},
	} {
		path, err := writeScript(model.SchedulerPBS, &model.JobSpec{Name: "j", Command: "true", Specs: &model.ScriptSpecs{}, Array: &c.array}, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(path)
		if script := string(data); !strings.Contains(script, c.want) || strings.Contains(script, "#PBS -J") != (c.want != "") {
			t.Errorf("%+v: want %q in:\n%s", c.array, c.want, script)
		}
	}
}

func TestRefusedScriptLeavesNoFile(t *testing.T) {
	dir := t.TempDir()
	specs := &model.ScriptSpecs{Spec: &model.ResourceSpec{RanksPerNode: 2, Ranks: 4, CpusPerRank: 1}}
	if _, err := writeScript(model.SchedulerPBS, &model.JobSpec{Name: "j", Command: "true", Specs: specs}, dir); err == nil {
		t.Fatal("ranks per node without a node count were accepted")
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}
