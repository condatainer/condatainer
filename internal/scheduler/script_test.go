package scheduler

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// A scheduler stops reading directives at the first command, so a directive after it
// is not part of the script's request.
func TestScriptDirectivesAreReadFromTheHeaderOnly(t *testing.T) {
	for name, tc := range map[string]struct {
		sched model.SchedulerType
		line  string
	}{
		"slurm": {model.SchedulerSLURM, "#SBATCH --cpus-per-task=%d"},
		"pbs":   {model.SchedulerPBS, "#PBS -l select=1:ncpus=%d"},
		"lsf":   {model.SchedulerLSF, "#BSUB -n %d"},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "job.sh")
			text := "#!/bin/bash\n" + fmt.Sprintf(tc.line, 4) + "\necho start\n" + fmt.Sprintf(tc.line, 16) + "\n"
			if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
				t.Fatal(err)
			}
			specs, err := readSpecs(tc.sched, path)
			if err != nil {
				t.Fatal(err)
			}
			if len(specs.RawFlags) != 1 || !strings.HasSuffix(specs.RawFlags[0], "4") {
				t.Errorf("RawFlags = %v, want only the header's directive", specs.RawFlags)
			}
		})
	}
}

// An array job takes the --array file, the log folder and the job name as written,
// and runs nothing found in them.
func TestArrayJobTakesPathsAsWritten(t *testing.T) {
	for _, tc := range []struct{ name, stderr, ext string }{
		{"combined", "", ".log"},
		{"separate", "other.err", ".out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			dir := filepath.Join(work, "my logs $(touch ran1) `touch ran2` \"v2\"")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			input := filepath.Join(dir, "inputs $(touch ran3); list.txt")
			if err := os.WriteFile(input, []byte("first\nsecond\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			script, err := writeScript(model.SchedulerSLURM, &model.JobSpec{
				Name:    "job $(touch ran4)",
				Command: `echo "args=$ARRAY_ARGS"`,
				Specs:   &model.ScriptSpecs{Control: model.RuntimeConfig{Stderr: tc.stderr}},
				Array:   &model.ArraySpec{InputFile: input, Count: 2},
			}, dir)
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", script)
			cmd.Dir = work
			cmd.Env = append(os.Environ(), "SLURM_ARRAY_TASK_ID=2")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			log, err := os.ReadFile(filepath.Join(dir, "job $(touch ran4)_2_second"+tc.ext))
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"args=second", "Array File:     " + input} {
				if !strings.Contains(strings.Join(strings.Fields(string(log)), " "), strings.Join(strings.Fields(want), " ")) {
					t.Errorf("log misses %q:\n%s", want, log)
				}
			}
			if ran, _ := filepath.Glob(filepath.Join(work, "ran*")); len(ran) > 0 {
				t.Errorf("the script ran text from a path: %v", ran)
			}
		})
	}
}

// A job script prints its paths and names as written, runs nothing found in
// them, and removes no file but its own.
func TestJobScriptRunsNothingFromItsPaths(t *testing.T) {
	for name, sched := range map[string]model.SchedulerType{
		"slurm":    model.SchedulerSLURM,
		"pbs":      model.SchedulerPBS,
		"lsf":      model.SchedulerLSF,
		"htcondor": model.SchedulerHTCondor,
	} {
		t.Run(name, func(t *testing.T) {
			work := t.TempDir()
			bystander := filepath.Join(work, "my")
			if err := os.WriteFile(bystander, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(work, "my logs $(touch ran1) `touch ran2` \"v2\"")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			literal := map[string]string{
				"Job Name:": "name $(touch ran3)",
				"Script:":   dir + "/it's.sh",
				"Project:":  dir,
			}
			written, err := writeScript(sched, &model.JobSpec{
				Name:    "job $(touch ran4)",
				Command: "true",
				Specs: &model.ScriptSpecs{
					ScriptPath: literal["Script:"],
					Control:    model.RuntimeConfig{JobName: literal["Job Name:"]},
				},
				Metadata: []model.HeaderRow{{Name: "Project", Value: literal["Project:"]}},
			}, dir)
			if err != nil {
				t.Fatal(err)
			}
			// HTCondor returns its submit file, and the wrapper beside it is the shell script.
			script := written
			if name == "htcondor" {
				script = strings.TrimSuffix(written, ".sub") + ".sh"
			}
			cmd := exec.Command("bash", script)
			cmd.Dir = work
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			printed := strings.Join(strings.Fields(string(out)), " ")
			for key, value := range literal {
				if want := strings.Join(strings.Fields(key+" "+value), " "); !strings.Contains(printed, want) {
					t.Errorf("output misses %q:\n%s", want, out)
				}
			}
			if ran, _ := filepath.Glob(filepath.Join(work, "ran*")); len(ran) > 0 {
				t.Errorf("the script ran text from a path: %v", ran)
			}
			if left, _ := os.ReadDir(dir); len(left) > 0 {
				t.Errorf("the script left its own files: %v", left)
			}
			if _, err := os.Stat(bystander); err != nil {
				t.Errorf("the script removed another file: %v", err)
			}
		})
	}
}

// startJobScript writes a SLURM job script for command and starts it.
func startJobScript(t *testing.T, command string) (*exec.Cmd, *strings.Builder) {
	t.Helper()
	script, err := writeScript(model.SchedulerSLURM, &model.JobSpec{Name: "job", Command: command, Specs: &model.ScriptSpecs{}}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out := &strings.Builder{}
	cmd := exec.Command("bash", script)
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd, out
}

// A cancel reaches the job script alone. Its command gets the signal, and the script ends after it, with its code.
func TestJobScriptPassesAStopOn(t *testing.T) {
	dir := t.TempDir()
	command := `bash -c 'trap "sleep 0.3; : > $0/saved; exit 9" TERM; : > "$0/started"; while :; do sleep 0.05; done' ` + dir
	job, out := startJobScript(t, command)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the command did not start")
		}
	}
	if err := job.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	_ = job.Wait()
	if code := job.ProcessState.ExitCode(); code != 9 {
		t.Errorf("exit code %d, want the command's 9:\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "saved")); err != nil {
		t.Error("the script did not wait for its command")
	}
}

// Where each run reads the script, a stopped run leaves it for the next one. A run that ends by itself removes it.
func TestAStoppedRunKeepsAScriptThatIsReadAtStart(t *testing.T) {
	for kind, signals := range map[model.SchedulerType][]syscall.Signal{
		model.SchedulerHTCondor: {0, syscall.SIGTERM}, model.SchedulerSLURM: {0, syscall.SIGTERM}, model.SchedulerLSF: {syscall.SIGUSR2},
	} {
		for _, sig := range signals {
			dir := t.TempDir()
			command := "true"
			if sig != 0 {
				command = `bash -c ': > "$0/started"; exec sleep 30' ` + dir
			}
			script, err := writeScript(kind, &model.JobSpec{Name: "job", Command: command, Specs: &model.ScriptSpecs{}}, dir)
			if err != nil {
				t.Fatal(err)
			}
			script = strings.TrimSuffix(script, ".sub")
			if kind == model.SchedulerHTCondor {
				script += ".sh"
			}
			out := &strings.Builder{}
			job := exec.Command("bash", script)
			job.Stdout, job.Stderr = out, out
			if err := job.Start(); err != nil {
				t.Fatal(err)
			}
			if sig != 0 {
				for i := 0; i < 250; i++ {
					if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				_ = job.Process.Signal(sig)
			}
			_ = job.Wait()
			if !strings.Contains(out.String(), "Exit Code:") {
				t.Errorf("%s, signal %d: the log has no footer:\n%s", kind, sig, out)
			}
			_, err = os.Stat(script)
			if kept, want := err == nil, kind == model.SchedulerHTCondor && sig != 0; kept != want {
				t.Errorf("%s, signal %d: script kept = %v, want %v", kind, sig, kept, want)
			}
		}
	}
}

// A Slurm job adds to its log when it runs again, and starts it empty on the first run. A script's own open mode decides alone.
func TestSlurmKeepsTheLogOfTheFirstRun(t *testing.T) {
	for _, own := range []string{"", "--open-mode=truncate"} {
		dir := t.TempDir()
		specs := &model.ScriptSpecs{}
		if own != "" {
			specs.RemainingFlags = []string{own}
		}
		script, err := writeScript(model.SchedulerSLURM, &model.JobSpec{Name: "job", Command: "true", Specs: specs, KeepScript: true}, dir)
		if err != nil {
			t.Fatal(err)
		}
		text, _ := os.ReadFile(script)
		if got := strings.Contains(string(text), "--open-mode=append"); got != (own == "") {
			t.Errorf("own mode %q: append written = %v", own, got)
		}
		if own != "" {
			continue
		}
		log := filepath.Join(dir, "log")
		if err := os.WriteFile(log, []byte("old job\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for run, env := range []string{"SLURM_RESTART_COUNT=", "SLURM_RESTART_COUNT=1"} {
			f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			job := exec.Command("bash", script)
			job.Env, job.Stdout, job.Stderr = append(os.Environ(), env), f, f
			_ = job.Run()
			f.Close()
			data, _ := os.ReadFile(log)
			if n := strings.Count(string(data), "Exit Code:"); n != run+1 || strings.Contains(string(data), "old job") {
				t.Errorf("run %d: the log holds %d runs:\n%s", run+1, n, data)
			}
		}
	}
}

func TestJobScriptCommandReadsItsHereDocument(t *testing.T) {
	job, out := startJobScript(t, "bash -c 'read -r a; echo \"got $a\"; exit 4' << 'EOF_IN'\nit's $HOME\nEOF_IN")
	_ = job.Wait()
	if code := job.ProcessState.ExitCode(); code != 4 || !strings.Contains(out.String(), "got it's $HOME\n") {
		t.Errorf("exit code %d, output:\n%s", code, out)
	}
}
