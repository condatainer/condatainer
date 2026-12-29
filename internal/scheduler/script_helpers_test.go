package scheduler

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/utils/units"
)

func TestResourceEnvVars(t *testing.T) {
	tests := []struct {
		name     string
		rs       *ResourceSpec
		wantVars map[string]string
	}{
		{
			name: "OpenMP: 1 task, 8 CPUs, 32GB per node",
			rs: &ResourceSpec{
				Nodes:        1,
				Ntasks:       1,
				TasksPerNode: 1,
				CpusPerTask:  8,
				MemPerNodeMB: 32768,
			},
			wantVars: map[string]string{
				"NNODE":          "1",
				"NRANK":          "1",
				"NCPU":           "8",
				"NRANK_PER_NODE": "1",
				"MEM":            "32768", // 32768 / 1 task
				"MEM_GB":         "32",
			},
		},
		{
			name: "MPI: 2 nodes, 16 tasks, 8 tasks/node, 1 CPU/task, 4GB per CPU",
			rs: &ResourceSpec{
				Nodes:        2,
				Ntasks:       16,
				TasksPerNode: 8,
				CpusPerTask:  1,
				MemPerCpuMB:  4096,
			},
			wantVars: map[string]string{
				"NNODE":          "2",
				"NRANK":          "16",
				"NCPU":           "1",
				"NRANK_PER_NODE": "8",
				"MEM":            "4096", // 4096 * 1 CPU/task
				"MEM_GB":         "4",
			},
		},
		{
			name: "Hybrid: 2 nodes, 8 tasks, 4 tasks/node, 4 CPUs/task, 64GB per node",
			rs: &ResourceSpec{
				Nodes:        2,
				Ntasks:       8,
				TasksPerNode: 4,
				CpusPerTask:  4,
				MemPerNodeMB: 65536,
			},
			wantVars: map[string]string{
				"NNODE":          "2",
				"NRANK":          "8",
				"NCPU":           "4",
				"NRANK_PER_NODE": "4",
				"MEM":            "16384", // 65536 / 4 tasks/node
				"MEM_GB":         "16",
			},
		},
		{
			name: "Manually-constructed spec with Nodes but no TasksPerNode",
			rs: &ResourceSpec{
				Nodes:        2, // Nodes specified
				Ntasks:       7,
				TasksPerNode: 0, // Free distribution (manual edge case; parsing would set this to 4)
				CpusPerTask:  1,
				MemPerCpuMB:  8192,
			},
			wantVars: map[string]string{
				"NNODE":  "2",
				"NRANK":  "7",
				"NCPU":   "1",
				"MEM":    "8192", // 8192 * 1 CPU/task
				"MEM_GB": "8",
			},
		},
		{
			name: "Free-Distribution MPI without Nodes: 7 tasks only, no node info, 1 CPU/task, 8GB per CPU",
			rs: &ResourceSpec{
				Nodes:        0, // Not set - no node info
				Ntasks:       7,
				TasksPerNode: 0, // Free distribution
				CpusPerTask:  1,
				MemPerCpuMB:  8192,
			},
			wantVars: map[string]string{
				"NNODE":  "1", // Defaults to 1
				"NRANK":  "7",
				"NCPU":   "1",
				"MEM":    "8192", // 8192 * 1 CPU/task
				"MEM_GB": "8",
			},
		},
		{
			name: "OpenMP with MemPerCpuMB: Nodes=0, 1 task, 16 CPUs, 2GB per CPU",
			rs: &ResourceSpec{
				Nodes:        0, // Not set - single node implied
				Ntasks:       1,
				TasksPerNode: 1,
				CpusPerTask:  16,
				MemPerCpuMB:  2048,
			},
			wantVars: map[string]string{
				"NNODE":          "1", // Defaults to 1
				"NRANK":          "1",
				"NCPU":           "16",
				"NRANK_PER_NODE": "1",
				"MEM":            "32768", // 2048 * 16 CPUs/task
				"MEM_GB":         "32",
			},
		},
		{
			name: "No memory specified",
			rs: &ResourceSpec{
				Nodes:        2,
				Ntasks:       8,
				TasksPerNode: 4,
				CpusPerTask:  2,
			},
			wantVars: map[string]string{
				"NNODE":          "2",
				"NRANK":          "8",
				"NCPU":           "2",
				"NRANK_PER_NODE": "4",
			},
		},
		{
			name: "Minimal defaults: nil ResourceSpec",
			rs:   nil,
			wantVars: map[string]string{
				"NNODE": "1",
				"NRANK": "1",
				"NCPU":  "1",
			},
		},
		{
			name: "Ntasks from topology: 2 nodes, 4 tasks/node (Ntasks not set)",
			rs: &ResourceSpec{
				Nodes:        2,
				TasksPerNode: 4,
				CpusPerTask:  2,
			},
			wantVars: map[string]string{
				"NNODE":          "2",
				"NRANK":          "8", // 2 * 4
				"NCPU":           "2",
				"NRANK_PER_NODE": "4",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			envVars := ResourceEnvVars(tt.rs)

			// Convert slice to map for easier checking
			gotMap := make(map[string]string)
			for _, env := range envVars {
				parts := strings.SplitN(env, "=", 2)
				if len(parts) == 2 {
					gotMap[parts[0]] = parts[1]
				}
			}

			// Check expected variables exist with correct values, and that each has a CNT_ copy
			// with the same value.
			if v, exists := gotMap["OMP_NUM_THREADS"]; exists {
				t.Errorf("OMP_NUM_THREADS = %q is set; only a run sets it", v)
			}
			for key, wantVal := range tt.wantVars {
				names := []string{key, "CNT_" + key}
				for _, name := range names {
					gotVal, exists := gotMap[name]
					if !exists {
						t.Errorf("Expected variable %s not found in output", name)
						continue
					}
					if gotVal != wantVal {
						t.Errorf("Variable %s = %q; want %q", name, gotVal, wantVal)
					}
				}
			}

			// Variables the spec cannot fill are left out, not defaulted.
			for _, key := range []string{"NRANK_PER_NODE", "MEM", "MEM_GB"} {
				if _, want := tt.wantVars[key]; !want {
					for _, name := range []string{key, "CNT_" + key} {
						if v, exists := gotMap[name]; exists {
							t.Errorf("Variable %s = %q is set; want it absent", name, v)
						}
					}
				}
			}

		})
	}
}

// A scheduler stops reading directives at the first command, so a directive after it
// is not part of the script's request.
func TestScriptDirectivesAreReadFromTheHeaderOnly(t *testing.T) {
	for name, tc := range map[string]struct {
		sched SchedulerType
		line  string
	}{
		"slurm": {SchedulerSLURM, "#SBATCH --cpus-per-task=%d"},
		"pbs":   {SchedulerPBS, "#PBS -l select=1:ncpus=%d"},
		"lsf":   {SchedulerLSF, "#BSUB -n %d"},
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

func TestStripInlineComment(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"No comment", "--cpus-per-task=8", "--cpus-per-task=8"},
		{"With comment", "--cpus-per-task=8  # This is a comment", "--cpus-per-task=8"},
		{"Comment only", "# Just a comment", ""},
		{"Multiple hashes", "--mem=16G # First # Second", "--mem=16G"},
		{"Hash in value needs escaping", "foo=bar#baz", "foo=bar"},
		{"Whitespace around comment", "--time=02:00:00   #   Time limit  ", "--time=02:00:00"},
		{"Empty after hash", "value #", "value"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := stripInlineComment(tt.input)
			if got != tt.want {
				t.Errorf("stripInlineComment(%q) = %q, want %q", tt.input, got, tt.want)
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
			script, err := writeScript(SchedulerSLURM, &JobSpec{
				Name:    "job $(touch ran4)",
				Command: `echo "args=$ARRAY_ARGS"`,
				Specs:   &ScriptSpecs{Control: RuntimeConfig{Stderr: tc.stderr}},
				Array:   &ArraySpec{InputFile: input, Count: 2},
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
	for name, sched := range map[string]SchedulerType{
		"slurm":    SchedulerSLURM,
		"pbs":      SchedulerPBS,
		"lsf":      SchedulerLSF,
		"htcondor": SchedulerHTCondor,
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
			written, err := writeScript(sched, &JobSpec{
				Name:    "job $(touch ran4)",
				Command: "true",
				Specs: &ScriptSpecs{
					ScriptPath: literal["Script:"],
					Control:    RuntimeConfig{JobName: literal["Job Name:"]},
				},
				Metadata: []HeaderRow{{"Project", literal["Project:"]}},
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

func TestWriteJobHeaderProxyStartShowsItsError(t *testing.T) {
	var out strings.Builder
	writeJobHeader(&out, "$ID", &ScriptSpecs{ProxyVia: "login1"}, nil, nil, nil)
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

// startJobScript writes a SLURM job script for command and starts it.
func startJobScript(t *testing.T, command string) (*exec.Cmd, *strings.Builder) {
	t.Helper()
	script, err := writeScript(SchedulerSLURM, &JobSpec{Name: "job", Command: command, Specs: &ScriptSpecs{}}, t.TempDir())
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

func TestJobScriptCommandReadsItsHereDocument(t *testing.T) {
	job, out := startJobScript(t, "bash -c 'read -r a; echo \"got $a\"; exit 4' << 'EOF_IN'\nit's $HOME\nEOF_IN")
	_ = job.Wait()
	if code := job.ProcessState.ExitCode(); code != 4 || !strings.Contains(out.String(), "got it's $HOME\n") {
		t.Errorf("exit code %d, output:\n%s", code, out)
	}
}
