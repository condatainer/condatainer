package scheduler

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/scheduler/directive"
	"github.com/condatainer/condatainer/internal/scheduler/htcondor"
	"github.com/condatainer/condatainer/internal/scheduler/jobrequest"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// Resource headers with one line each are taken as written, a bare size as GiB and a bare time as hours.
func TestPlainResources(t *testing.T) {
	var h struct{ jobrequest.Resources }
	if _, err := notation.DecodeHeader([]byte("#NCPU: 8\n#MEM: 1.5\n#TIME: 1-12\n#GPU: a100:2\n"), &h); err != nil {
		t.Fatal(err)
	}
	r := PlainResources(h.Resources)
	if r.CpusPerRank != 8 || r.MemPerRankMB != 1536 || r.Time != 36*time.Hour || r.Gpu == nil || r.Gpu.Count != 2 {
		t.Errorf("resources = %+v", r)
	}
}

// The headers of an MPI script give the ranks and the nodes, and the size of one rank.
func TestRankHeaders(t *testing.T) {
	withHost(t)
	for name, tc := range map[string]struct {
		text string
		want model.ResourceSpec
	}{
		"spread over nodes": {"#NRANK: 7\n#NNODE: 2\n#MEM: 4G\n#GPU: 1\n", model.ResourceSpec{Ranks: 7, Nodes: 2, RanksPerNode: 4, MemPerRankMB: 4096}},
		"placed freely":     {"#NRANK: 8\n", model.ResourceSpec{Ranks: 8, MemPerRankMB: 2048}},
		"one rank":          {"#NCPU: 1\n#MEM: 4G\n", model.ResourceSpec{Ranks: 1, Nodes: 1, RanksPerNode: 1, MemPerRankMB: 4096}},
	} {
		t.Run(name, func(t *testing.T) {
			specs, err := readHeaderScript(t, "#!/bin/bash\n"+tc.text)
			if err != nil {
				t.Fatal(err)
			}
			got := *specs.Spec
			if got.Ranks != tc.want.Ranks || got.Nodes != tc.want.Nodes || got.RanksPerNode != tc.want.RanksPerNode || got.MemPerRankMB != tc.want.MemPerRankMB || got.MemPerNodeMB != 0 {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
			if got.Gpu != nil && got.Gpu.Per != model.GpuPerRank {
				t.Errorf("the GPUs are not for each rank: %+v", got.Gpu)
			}
		})
	}
}

// Every scheduler asks for the memory and the GPUs of each rank, however the ranks fall on the nodes.
func TestPerRankRequests(t *testing.T) {
	rs := func(ranks, nodes int) *model.ResourceSpec {
		rs := &model.ResourceSpec{CpusPerRank: 2, MemPerRankMB: 1000, Gpu: &model.GpuSpec{Count: 1, Per: model.GpuPerRank}}
		rs.Spread(ranks, nodes)
		return rs
	}
	for _, tc := range []struct {
		sched        model.SchedulerType
		ranks, nodes int
		want         []string
	}{
		{model.SchedulerSLURM, 8, 2, []string{"--nodes=2", "--ntasks-per-node=4", "--mem-per-cpu=500mb", "--gpus-per-node=4"}},
		{model.SchedulerSLURM, 7, 2, []string{"--nodes=2", "--ntasks-per-node=4", "--gpus-per-task=1"}},
		{model.SchedulerSLURM, 8, 0, []string{"--ntasks=8", "--mem-per-cpu=500mb", "--gpus-per-task=1"}},
		{model.SchedulerPBS, 8, 2, []string{"select=2:ncpus=8:mpiprocs=4:ompthreads=2:mem=4000mb:ngpus=4"}},
		{model.SchedulerPBS, 7, 2, []string{"select=1:ncpus=8:mpiprocs=4:ompthreads=2:mem=4000mb:ngpus=4+1:ncpus=6:mpiprocs=3:ompthreads=2:mem=3000mb:ngpus=3"}},
		{model.SchedulerPBS, 8, 0, []string{"select=8:ncpus=2:mem=1000mb:ngpus=1"}},
		{model.SchedulerLSF, 8, 2, []string{"span[ptile=4] affinity[core(2)] rusage[mem=4000MB]", `-gpu "num=4"`}},
		{model.SchedulerLSF, 7, 2, []string{"span[ptile=4]", `-gpu "num=1/task"`}},
		{model.SchedulerLSF, 8, 0, []string{"-n 8", "rusage[mem=1000MB/task]", `-gpu "num=1/task"`}},
	} {
		path, err := writeScript(tc.sched, &model.JobSpec{Name: "j", Command: "true", Specs: &model.ScriptSpecs{Spec: rs(tc.ranks, tc.nodes)}}, t.TempDir())
		if err != nil {
			t.Errorf("%s, %d ranks on %d nodes: %v", tc.sched, tc.ranks, tc.nodes, err)
			continue
		}
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range tc.want {
			if !strings.Contains(string(body), want) {
				t.Errorf("%s, %d ranks on %d nodes: no %q in\n%s", tc.sched, tc.ranks, tc.nodes, want, body)
			}
		}
	}
}

// withHost makes HostType find the named scheduler binaries, and no others. A qsub is PBS's, with pbs_rstat beside it.
func withHost(t *testing.T, binaries ...string) {
	t.Helper()
	dir := t.TempDir()
	if slices.Contains(binaries, "qsub") {
		binaries = append(binaries, "pbs_rstat")
	}
	for _, name := range binaries {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
}

func readHeaderScript(t *testing.T, text string) (*model.ScriptSpecs, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "job.sh")
	if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	return readScriptSpecs(path, runHeaders(t, text, nil))
}

// The resources come from the current scheduler's directives when one sets a resource, else the
// #KEY: headers, else another scheduler's directives. Job control is read from both.
func TestScriptSourceOrder(t *testing.T) {
	const both = "#!/bin/bash\n#SBATCH --cpus-per-task=2\n#NCPU: 8\n#PARTITION: gpu\n"
	for name, tc := range map[string]struct {
		host  []string
		text  string
		cpus  int
		part  string
		isJob bool
	}{
		"headers alone, no scheduler":                           {nil, "#NCPU: 8\n#MEM: 4G\n#PARTITION: gpu\n", 8, "gpu", true},
		"directives give resources, headers name the partition": {[]string{"sbatch"}, both, 2, "gpu", true},
		"headers beat foreign ones":                             {[]string{"qsub"}, both, 8, "gpu", true},
		"a name alone is a job":                                 {nil, "#NAME: job\n", 1, "", true},
		"directives alone still work":                           {[]string{"sbatch"}, "#SBATCH --cpus-per-task=2\n", 2, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			withHost(t, tc.host...)
			specs, err := readHeaderScript(t, tc.text)
			if err != nil {
				t.Fatal(err)
			}
			if specs.HasDirectives != tc.isJob || specs.Spec.CpusPerRank != tc.cpus || specs.Control.Partition != tc.part {
				t.Errorf("job=%v cpus=%d partition=%q; want job=%v cpus=%d partition=%q",
					specs.HasDirectives, specs.Spec.CpusPerRank, specs.Control.Partition, tc.isJob, tc.cpus, tc.part)
			}
		})
	}
}

func TestHeaderScriptSpecs(t *testing.T) {
	withHost(t)
	specs, err := readHeaderScript(t, "#NCPU: 4\n#MEM: 8G\n#TIME: 3h\n#GPU: a100:2\n#NAME: align\n#OUTPUT: out.log\n#ERROR: err.log\n#ACCOUNT: lab\n")
	if err != nil {
		t.Fatal(err)
	}
	s, c := specs.Spec, specs.Control
	if s.CpusPerRank != 4 || s.MemPerRankMB != 8192 || s.Time != 3*time.Hour || s.Gpu == nil || s.Gpu.Count != 2 || s.Nodes != 1 {
		t.Errorf("spec = %+v", s)
	}
	if c.JobName != "align" || c.Stdout != "out.log" || c.Stderr != "err.log" || c.Account != "lab" {
		t.Errorf("control = %+v", c)
	}
}

// A directive that sets no resource passes through and does not hide the headers.
func TestHeadersGiveResourcesBesideANonResourceDirective(t *testing.T) {
	for name, tc := range map[string]struct {
		host, directive, remaining string
	}{
		"slurm": {"sbatch", "#SBATCH --nodelist=node1", "--nodelist=node1"},
		"pbs":   {"qsub", "#PBS -V", "-V"},
		"lsf":   {"bsub", "#BSUB -G labgroup", "-G labgroup"},
	} {
		t.Run(name, func(t *testing.T) {
			withHost(t, tc.host)
			specs, err := readHeaderScript(t, "#!/bin/bash\n"+tc.directive+"\n#NCPU: 8\n#MEM: 4G\n")
			if err != nil {
				t.Fatal(err)
			}
			if !specs.HasDirectives || specs.Spec == nil || specs.Spec.CpusPerRank != 8 || specs.Spec.MemPerRankMB != 4096 {
				t.Errorf("directives=%v spec=%+v, want the headers' 8 CPUs and 4G", specs.HasDirectives, specs.Spec)
			}
			if !slices.Contains(specs.RemainingFlags, tc.remaining) {
				t.Errorf("remaining = %v, want %q to pass through", specs.RemainingFlags, tc.remaining)
			}
		})
	}
}

// With no headers, a lone directive that sets no resource leaves the scheduler defaults.
func TestNonResourceDirectiveAloneKeepsDefaults(t *testing.T) {
	withHost(t, "sbatch")
	specs, err := readHeaderScript(t, "#!/bin/bash\n#SBATCH --nodelist=node1\n")
	if err != nil {
		t.Fatal(err)
	}
	if !specs.HasDirectives || specs.Spec == nil || specs.Spec.CpusPerRank != model.GetSpecDefaults().CpusPerRank {
		t.Errorf("directives=%v spec=%+v, want the defaults", specs.HasDirectives, specs.Spec)
	}
}

// A job control directive is not a resource, so the headers still give the resources.
func TestJobControlDirectiveDoesNotHideHeaders(t *testing.T) {
	withHost(t, "sbatch")
	specs, err := readHeaderScript(t, "#!/bin/bash\n#SBATCH --job-name=align\n#SBATCH --mail-user=a@b.org\n#NCPU: 4\n")
	if err != nil {
		t.Fatal(err)
	}
	if specs.Spec.CpusPerRank != 4 || specs.Control.JobName != "align" || specs.Control.MailUser != "a@b.org" {
		t.Errorf("cpus=%d control=%+v, want 4 CPUs and the directives' name and mail", specs.Spec.CpusPerRank, specs.Control)
	}
}

// A directive that sets a resource wins, and a resource header beside it is ignored.
func TestResourceDirectiveBeatsResourceHeaders(t *testing.T) {
	withHost(t, "sbatch")
	specs, err := readHeaderScript(t, "#!/bin/bash\n#SBATCH --cpus-per-task=2\n#NCPU: 8\n#MEM: 4G\n")
	if err != nil {
		t.Fatal(err)
	}
	if specs.Spec.CpusPerRank != 2 {
		t.Errorf("cpus = %d, want the directive's 2", specs.Spec.CpusPerRank)
	}
}

// Job control from the headers joins the directives', field by field.
func TestJobControlComesFromBothSources(t *testing.T) {
	withHost(t, "sbatch")
	specs, err := readHeaderScript(t, "#!/bin/bash\n#SBATCH --cpus-per-task=2\n#SBATCH --partition=short\n#NAME: align\n#ACCOUNT: lab\n")
	if err != nil {
		t.Fatal(err)
	}
	if c := specs.Control; c.Partition != "short" || c.JobName != "align" || c.Account != "lab" {
		t.Errorf("control = %+v, want the directive's partition and the headers' name and account", c)
	}
}

// A field named in both a directive and a header is refused, naming both.
func TestJobControlNamedTwiceIsRefused(t *testing.T) {
	withHost(t, "sbatch")
	_, err := readHeaderScript(t, "#!/bin/bash\n#SBATCH --partition=short\n#NCPU: 4\n#PARTITION: long\n")
	if !errors.Is(err, model.ErrInvalidHeader) || !strings.Contains(err.Error(), "#PARTITION on line 4") ||
		!strings.Contains(err.Error(), "#SBATCH --partition=short") {
		t.Fatalf("err = %v, want both lines named", err)
	}
}

// Directives whose resources do not parse stay unparsed, with or without headers.
func TestUnparsedDirectivesStayUnparsedWithHeaders(t *testing.T) {
	withHost(t, "sbatch")
	specs, err := readHeaderScript(t, "#!/bin/bash\n#SBATCH --nodelist=n01,n02\n#NCPU: 8\n")
	if err != nil {
		t.Fatal(err)
	}
	if !model.IsUnparsed(specs) {
		t.Errorf("spec = %+v, want the directives left unparsed", specs.Spec)
	}
}

// runHeaders decodes a run script's job headers, as runscript does, with the slots bound.
func runHeaders(t *testing.T, text string, bound map[string]string) jobHeaders {
	t.Helper()
	var h struct {
		jobrequest.RunResources
		jobrequest.Control
	}
	if _, err := notation.DecodeHeader([]byte(text), &h, "#SBATCH"); err != nil {
		t.Fatal(err)
	}
	return jobHeaders{request: jobrequest.Request{Resources: h.RunResources, Control: h.Control}, subjects: jobrequest.Subjects{Bound: bound}}
}

func writeJob(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "job.sh")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// A run script's headers choose their line by the bound slots, and the specs say which line and why, with the lines chosen as written.
func TestRunHeadersChooseByTheBoundSlots(t *testing.T) {
	withHost(t)
	text := "#!/bin/bash\n#MEM: 40G\n#MEM: 56G slot.genome=grch38\n#NAME: align\n"
	specs, err := readScriptSpecs(writeJob(t, text), runHeaders(t, text, map[string]string{"genome": "grch38/genome/gencode"}))
	if err != nil {
		t.Fatal(err)
	}
	if specs.Spec.MemPerRankMB != 56<<10 || specs.Control.JobName != "align" {
		t.Errorf("spec = %+v, control = %+v", specs.Spec, specs.Control)
	}
	if len(specs.Conditions) != 1 || specs.Conditions[0].Line != 3 || specs.Conditions[0].Because != "genome matched grch38" {
		t.Errorf("conditions = %+v", specs.Conditions)
	}
	if want := []string{"#MEM: 56G slot.genome=grch38", "#NAME: align"}; !slices.Equal(specs.RawFlags, want) {
		t.Errorf("raw = %q, want %q", specs.RawFlags, want)
	}
}

// A script whose directives set resources refuses a conditional header, since ignoring it would hide the condition.
func TestConditionalHeaderBesideNativeResourcesIsRefused(t *testing.T) {
	text := "#!/bin/bash\n#SBATCH --mem=8G\n#MEM: 56G slot.genome=grch38\n"
	path := writeJob(t, text)
	lines, err := directive.ReadLines(path)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := parseNativeScript(path, lines, KindOf(model.SchedulerSLURM))
	if err != nil || parsed == nil {
		t.Fatalf("native parse = %v, %v", parsed, err)
	}
	_, err = withHeaders(path, lines, parsed, nil, runHeaders(t, text, map[string]string{"genome": "grch38"}))
	if !errors.Is(err, model.ErrInvalidHeader) || !strings.Contains(err.Error(), "#MEM on line 3") ||
		!strings.Contains(err.Error(), "move the resources into the headers") {
		t.Fatalf("err = %v", err)
	}
}

// A native directive is found in the header block only, so a heredoc's #SBATCH is not one.
func TestHasNativeDirectives(t *testing.T) {
	for text, want := range map[string]bool{
		"#!/bin/bash\n#SBATCH --mem=8G\necho\n":                        true,
		"#!/bin/bash\r\n#BSUB -n 4\r\necho\r\n":                        true,
		"#!/bin/bash\n#NCPU: 4\necho\n":                                false,
		"#!/bin/bash\ncat > job.sh <<'EOF'\n#PBS -l walltime=1\nEOF\n": false,
	} {
		if got := HasNativeDirectives([]byte(text)); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}

// A shell script has "key = value" lines too, so only a .sub file is read as a submit file.
func TestHTCondorReadsOnlySubmitFiles(t *testing.T) {
	lines := []string{"request_cpus = 4", "queue"}
	if parsed, err := parseNativeScript("job.sh", lines, htcondor.Kind); err != nil || parsed != nil {
		t.Errorf("job.sh: %+v, %v; want nothing read", parsed, err)
	}
	if parsed, err := parseNativeScript("job.sub", lines, htcondor.Kind); err != nil || parsed == nil {
		t.Errorf("job.sub: %+v, %v; want it read", parsed, err)
	}
}
