package scheduler

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// writtenDirectives reads a script with the given directives and returns those of the job script written for it, or nil when it does not parse.
func writtenDirectives(t *testing.T, s Scheduler, lines ...string) (*ScriptSpecs, []string) {
	t.Helper()
	k := kindOf(s.GetType())
	specs, err := k.parse("job.sh", append([]string{"#!/bin/bash"}, lines...))
	if err != nil {
		t.Fatalf("%q: %v", lines, err)
	}
	if specs.Spec == nil {
		return specs, nil
	}
	path, err := s.CreateScriptWithSpec(&JobSpec{Name: "j", Command: "true", Specs: specs}, t.TempDir())
	if err != nil {
		t.Fatalf("%q: %v", lines, err)
	}
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for line := range strings.Lines(string(text)) {
		if rest, ok := strings.CutPrefix(line, k.prefix+" "); ok {
			out = append(out, strings.TrimSpace(rest))
		}
	}
	return specs, out
}

func TestSplitDirective(t *testing.T) {
	for in, want := range map[string][]string{
		"-c8":                           {"-c 8"},
		"-c\t8":                         {"-c 8"},
		"-c=8":                          {"-c=8"},
		"--mem   16G":                   {"--mem 16G"},
		"-p gpu --mem=16G -c 8":         {"-p gpu", "--mem=16G", "-c 8"},
		`--comment="a -c 8" -n2`:        {`--comment="a -c 8"`, "-n 2"},
		`--output=a\\ -b`:               {`--output=a\\`, "-b"},
		"--job-name=two words":          {"--job-name=two words"},
		"--nice -5":                     {"--nice -5"},
		"--requeue":                     {"--requeue"},
		"hetjob":                        {"hetjob"},
		"-H -c 4":                       {"-H", "-c 4"},
		"--wrap='x --mem=1G' --time=10": {"--wrap='x --mem=1G'", "--time=10"},
	} {
		if got := splitDirective(in, slurmAttached); !slices.Equal(got, want) {
			t.Errorf("splitDirective(%q) = %q, want %q", in, got, want)
		}
	}
	if got := splitDirective("-lselect=1 -qwork", pbsAttached); !slices.Equal(got, []string{"-l select=1", "-q work"}) {
		t.Errorf("PBS = %q", got)
	}
	if got := splitDirective(`-n8 -gpu "num=1" -W10`, lsfAttached); !slices.Equal(got, []string{"-n 8", `-gpu "num=1"`, "-W 10"}) {
		t.Errorf("LSF = %q", got)
	}
}

// Every way to write a resource reaches the job, and none is followed by a default that replaces it.
func TestDirectiveFormsReachTheJob(t *testing.T) {
	slurm, pbs, lsf := NewSlurmScheduler("/x/sbatch"), NewPbsScheduler("/x/qsub"), NewLsfScheduler("/x/bsub")
	for _, tc := range []struct {
		s     Scheduler
		lines []string
		want  []string
		none  []string // no directive may start with these
	}{
		{slurm, []string{"#SBATCH -c8"}, []string{"--cpus-per-task=8"}, []string{"--cpus-per-task=1", "-c"}},
		{slurm, []string{"#SBATCH -p gpu --mem=16G -c 8"}, []string{"--partition=gpu", "--mem=16384mb", "--cpus-per-task=8"}, nil},
		{slurm, []string{"#SBATCH --gres=gpu:1 --mem=16G"}, []string{"--gpus-per-node=1", "--mem=16384mb"}, nil},
		{slurm, []string{"#SBATCH --tasks-per-node=4"}, []string{"--ntasks=4"}, []string{"--ntasks=1", "--tasks-per-node"}},
		{slurm, []string{"#SBATCH -G2"}, []string{"--gpus-per-node=2", "--ntasks=1", "--nodes=1"}, []string{"-G"}},
		{slurm, []string{"#SBATCH --mem=0"}, []string{"--mem=0"}, []string{"--mem=2"}},
		{slurm, []string{"#SBATCH --mem-per-cpu=0"}, []string{"--mem-per-cpu=0"}, []string{"--mem="}},
		{slurm, []string{"#SBATCH -t 0"}, []string{"-t 0"}, []string{"--time"}},
		{slurm, []string{"#SBATCH --time=UNLIMITED"}, []string{"--time=UNLIMITED"}, []string{"--time=0"}},
		{slurm, []string{"#SBATCH --exclusive=user"}, []string{"--exclusive=user"}, nil},
		{slurm, []string{"#SBATCH --mail-type=END,TIME_LIMIT_80"}, []string{"--mail-type=END,TIME_LIMIT_80"}, []string{"--mail-type=END\n"}},
		{pbs, []string{"#PBS -lselect=1:ncpus=8:mem=16gb"}, []string{"-l select=1:ncpus=8:mem=16384mb"}, []string{"-l select=1:ncpus=1"}},
		{pbs, []string{"#PBS -l select=2:ncpus=8,place=scatter"}, []string{"-l select=2:ncpus=8", "-l place=scatter"}, nil},
		{pbs, []string{"#PBS -l place=scatter:excl"}, []string{"-l place=scatter:excl"}, []string{"-l place=excl"}},
		{pbs, []string{"#PBS -l place=excl,software=x"}, []string{"-l place=excl", "-l software=x"}, nil},
		{pbs, []string{"#PBS -l select=1:ncpus=2+1:ncpus=2,walltime=03:00:00"}, []string{"-l walltime=03:00:00"}, nil},
		{lsf, []string{"#BSUB -n8", `#BSUB -R "span[hosts=1]"`}, []string{"-n 8"}, []string{"-n 1"}},
		{lsf, []string{"#BSUB -n 4", `#BSUB -R "select[type==any] order[mem] span[hosts=1] rusage[mem=1000,tmp=50]"`},
			[]string{"-n 4", `-R "select[type==any] order[mem] rusage[tmp=50]"`, `-R "span[hosts=1] rusage[mem=1000MB]"`}, nil},
		{lsf, []string{`#BSUB -gpu "num=1:mode=shared:j_exclusive=yes"`}, []string{`-gpu "num=1:mode=shared:j_exclusive=yes"`}, nil},
	} {
		_, got := writtenDirectives(t, tc.s, tc.lines...)
		for _, want := range tc.want {
			if n := len(slices.DeleteFunc(slices.Clone(got), func(d string) bool { return d != want })); n != 1 {
				t.Errorf("%q: %q is written %d times in %q", tc.lines, want, n, got)
			}
		}
		for _, none := range tc.none {
			if slices.ContainsFunc(got, func(d string) bool { return strings.HasPrefix(d+"\n", none) && !slices.Contains(tc.want, d) }) {
				t.Errorf("%q: %q is written in %q", tc.lines, none, got)
			}
		}
	}
}

// A line that only passes through does not hide the #KEY: headers, and one that is read in part does.
func TestNativeResourcesOfAPartlyReadLine(t *testing.T) {
	pbs := NewPbsScheduler("/x/qsub")
	for line, want := range map[string]bool{"#PBS -l software=x": false, "#PBS -l software=x,walltime=1:00:00": true} {
		if specs, _ := writtenDirectives(t, pbs, line); specs.NativeResources != want {
			t.Errorf("%q: NativeResources = %v, want %v", line, specs.NativeResources, want)
		}
	}
}

func TestSlurmGpuRequestsThatDoNotParse(t *testing.T) {
	for _, line := range []string{"#SBATCH --gpus=a100:1,t4:1", "#SBATCH --gres=gpu:a100:x", "#SBATCH --gpus-per-node=a100:2K"} {
		if specs, _ := writtenDirectives(t, NewSlurmScheduler("/x/sbatch"), line); specs.Spec != nil {
			t.Errorf("%q gives %+v, want no spec", line, specs.Spec.Gpu)
		}
	}
}

func TestScriptWithAVeryLongLine(t *testing.T) {
	lines, err := scanLines(strings.NewReader("#!/bin/bash\r\n#SBATCH -c 2\nX=" + strings.Repeat("a", 1<<20) + "\n\nend"))
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 5 || lines[0] != "#!/bin/bash" || lines[3] != "" || lines[4] != "end" {
		t.Errorf("%d lines, first %q, last %q", len(lines), lines[0], lines[len(lines)-1])
	}
}
