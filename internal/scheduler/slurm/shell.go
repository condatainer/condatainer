package slurm

import (
	"fmt"
	"os"
	"slices"

	"github.com/condatainer/condatainer/internal/scheduler/directive"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// slurmShellFlags are the variables that replace a directive of the job script, by the directive that a script of ours has for it.
var slurmShellFlags = []struct{ variable, flag string }{
	{"SBATCH_JOB_NAME", "--job-name"},
	{"SBATCH_OUTPUT", "--output"},
	{"SBATCH_ERROR", "--error"},
	{"SBATCH_PARTITION", "--partition"},
	{"SBATCH_ACCOUNT", "--account"},
	{"SBATCH_TIMELIMIT", "--time"},
	{"SBATCH_MEM_PER_NODE", "--mem"},
	{"SBATCH_MEM_PER_CPU", "--mem-per-cpu"},
}

// slurmShellGpus are the variables that ask for GPUs. sbatch adds them to the --gpus-per-node of a script, or replaces it.
var slurmShellGpus = []string{"SBATCH_GPUS_PER_NODE", "SBATCH_GPUS", "SBATCH_GRES"}

// slurmShellSettings reads the SBATCH_ variables that have a field, for a job that asks for script. Any other is left to sbatch.
func slurmShellSettings(script *model.ScriptSpecs) (model.ShellSettings, error) {
	s := model.ShellSettings{
		Partition: os.Getenv("SBATCH_PARTITION"), Account: os.Getenv("SBATCH_ACCOUNT"),
		JobName: os.Getenv("SBATCH_JOB_NAME"), Stdout: os.Getenv("SBATCH_OUTPUT"), Stderr: os.Getenv("SBATCH_ERROR"),
	}
	if text := os.Getenv("SBATCH_TIMELIMIT"); slurmNoTimeLimit(text) {
		s.NoTimeLimit = true
	} else if text != "" {
		limit, err := readSlurmTime(text)
		if err != nil {
			return s, shellError("SBATCH_TIMELIMIT", err)
		}
		s.Resources.Time = limit
	}
	if err := slurmShellMem(&s, script.RawFlags); err != nil {
		return s, err
	}
	err := slurmShellGpu(&s, script.Spec)
	return s, err
}

// slurmShellMem reads the memory. A script with --mem-per-cpu ignores the memory for a node, and one with --mem the memory for a CPU.
func slurmShellMem(s *model.ShellSettings, scriptFlags []string) error {
	for _, form := range []struct {
		variable, otherFlag string
		field               *int64
	}{
		{"SBATCH_MEM_PER_NODE", "--mem-per-cpu", &s.Resources.MemPerNodeMB},
		{"SBATCH_MEM_PER_CPU", "--mem", &s.Resources.MemPerCpuMB},
	} {
		text := os.Getenv(form.variable)
		if text == "" || directive.Has(scriptFlags, form.otherFlag) {
			continue
		}
		if slurmZero(text) {
			s.WholeNodeMem = true
			continue
		}
		mb, err := directive.ParseMemoryMB(text)
		if err != nil {
			return shellError(form.variable, err)
		}
		*form.field = mb
	}
	return nil
}

// slurmShellGpu reads the GPUs of a job with the ranks and nodes of script, which can be nil.
//   - SBATCH_GPUS counts those of the job. It is divided over the nodes, unless Slurm chooses the nodes of several ranks.
func slurmShellGpu(s *model.ShellSettings, script *model.ResourceSpec) error {
	nodes, free := 1, false
	if script != nil {
		nodes, free = max(script.Nodes, 1), script.Nodes <= 0 && script.IsMPI()
	}
	for _, variable := range slurmShellGpus {
		text := os.Getenv(variable)
		if text == "" || !slurmShellGpuRead(variable) {
			continue
		}
		gpu, err := parseSlurmGpu(text)
		if err != nil {
			return shellError(variable, err)
		}
		if variable == "SBATCH_GPUS" && free {
			gpu.Per = model.GpuPerJob
		} else if variable == "SBATCH_GPUS" {
			if gpu.Count%nodes != 0 {
				return shellError(variable, fmt.Errorf("%d GPUs do not divide over %d nodes", gpu.Count, nodes))
			}
			gpu.Count /= nodes
		}
		s.Resources.Gpu = gpu
		return nil
	}
	return nil
}

func shellError(variable string, err error) error {
	return fmt.Errorf("this shell sets %s=%s: %w", variable, os.Getenv(variable), err)
}

// slurmShellArgs repeats the directives of a generated script that a variable of the shell would replace. On the command line they win.
//   - The variables stay in the shell that the job inherits.
//   - A directive that the script lacks is left to the variable.
func slurmShellArgs(scriptPath string) []string {
	lines, err := directive.ReadLines(scriptPath)
	if err != nil {
		return nil
	}
	flags := slurmDirectiveLines(lines)
	var args []string
	for _, s := range slurmShellFlags {
		if os.Getenv(s.variable) == "" {
			continue
		}
		if _, value, found := directive.Take(flags, s.flag); found {
			args = append(args, s.flag+"="+directive.Unquote(value))
		}
	}
	return args
}

// slurmShellGpuRead reports whether the GPUs of a variable are read. A --gres of anything else is left to sbatch.
func slurmShellGpuRead(variable string) bool {
	return variable != "SBATCH_GRES" || slurmGpuGres(os.Getenv(variable))
}

// slurmReadGpus are the variables whose GPUs the job script already asks for. sbatch runs without them, since it would add them again.
func slurmReadGpus() []string {
	return slices.DeleteFunc(slices.Clone(slurmShellGpus), func(v string) bool { return !slurmShellGpuRead(v) })
}
