package slurm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/scheduler/schedulertest"
)

// The generated script carries the --export directive, and sbatch is given the
// same value on its command line, where it wins over SBATCH_EXPORT.
func TestSlurmSubmitRepeatsExportOnTheCommandLine(t *testing.T) {
	t.Setenv("SBATCH_EXPORT", "")
	schedulertest.CaptureEnvNotes(t)
	jobSpec := &model.JobSpec{
		Name:    "test/job",
		Command: "echo hello",
		Specs: &model.ScriptSpecs{
			RemainingFlags: []string{"--export=NONE,FOO=bar"},
			Spec:           &model.ResourceSpec{CpusPerRank: 1},
		},
	}
	scriptPath, err := writeScript(jobSpec, t.TempDir())
	if err != nil {
		t.Fatalf("writeScript: %v", err)
	}
	content, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "#SBATCH --export=ALL,FOO=bar\n") || strings.Contains(string(content), "NONE") {
		t.Errorf("script does not carry the full-environment directive alone:\n%s", content)
	}
	if args := buildSlurmSubmitArgs(nil, scriptPath); args[0] != "--export=ALL,FOO=bar" {
		t.Errorf("sbatch arguments = %v, want --export first", args)
	}
}

// A script that is not one of ours carries no --export line, and gets no extra
// sbatch argument.
func TestSlurmExportArgWithoutDirective(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plain.sbatch")
	if err := os.WriteFile(path, []byte("#!/bin/bash\necho hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := slurmExportArg(path); got != "" {
		t.Errorf("slurmExportArg = %q, want none", got)
	}
}

// --- SLURM ------------------------------------------------------------------

func TestBuildSlurmDepFlag(t *testing.T) {
	tests := []struct {
		name string
		deps []model.Dependency
		want string
	}{
		{
			name: "no deps",
			deps: nil,
			want: "",
		},
		{
			name: "empty deps slice",
			deps: []model.Dependency{},
			want: "",
		},
		{
			name: "dep with no job IDs",
			deps: []model.Dependency{{Type: model.DependencyAfterOK, JobIDs: nil}},
			want: "",
		},
		{
			name: "single afterok",
			deps: []model.Dependency{{Type: model.DependencyAfterOK, JobIDs: []string{"123"}}},
			want: "--dependency=afterok:123",
		},
		{
			name: "single afternotok",
			deps: []model.Dependency{{Type: model.DependencyAfterNotOK, JobIDs: []string{"456"}}},
			want: "--dependency=afternotok:456",
		},
		{
			name: "single afterany",
			deps: []model.Dependency{{Type: model.DependencyAfterAny, JobIDs: []string{"789"}}},
			want: "--dependency=afterany:789",
		},
		{
			name: "afterok multiple IDs",
			deps: []model.Dependency{{Type: model.DependencyAfterOK, JobIDs: []string{"1", "2", "3"}}},
			want: "--dependency=afterok:1:2:3",
		},
		{
			name: "mixed types",
			deps: []model.Dependency{
				{Type: model.DependencyAfterOK, JobIDs: []string{"100", "101"}},
				{Type: model.DependencyAfterNotOK, JobIDs: []string{"200"}},
				{Type: model.DependencyAfterAny, JobIDs: []string{"300"}},
			},
			want: "--dependency=afterok:100:101,afternotok:200,afterany:300",
		},
		{
			name: "afternotok and afterany only",
			deps: []model.Dependency{
				{Type: model.DependencyAfterNotOK, JobIDs: []string{"10"}},
				{Type: model.DependencyAfterAny, JobIDs: []string{"20"}},
			},
			want: "--dependency=afternotok:10,afterany:20",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildSlurmDepFlag(tt.deps)
			if got != tt.want {
				t.Errorf("buildSlurmDepFlag() = %q; want %q", got, tt.want)
			}
		})
	}
}

// --- SLURM submit args (--kill-on-invalid-dep) -----------------------------------

func TestBuildSlurmSubmitArgs(t *testing.T) {
	const script = "job.sh"
	tests := []struct {
		name string
		deps []model.Dependency
		want []string
	}{
		{
			name: "no deps — no kill-on-invalid-dep",
			deps: nil,
			want: []string{script},
		},
		{
			name: "empty deps — no kill-on-invalid-dep",
			deps: []model.Dependency{},
			want: []string{script},
		},
		{
			name: "dep with no IDs — no kill-on-invalid-dep",
			deps: []model.Dependency{{Type: model.DependencyAfterOK, JobIDs: nil}},
			want: []string{script},
		},
		{
			name: "afterok dep — includes kill-on-invalid-dep",
			deps: []model.Dependency{{Type: model.DependencyAfterOK, JobIDs: []string{"123"}}},
			want: []string{"--dependency=afterok:123", "--kill-on-invalid-dep=yes", script},
		},
		{
			name: "mixed deps — includes kill-on-invalid-dep",
			deps: []model.Dependency{
				{Type: model.DependencyAfterOK, JobIDs: []string{"1", "2"}},
				{Type: model.DependencyAfterNotOK, JobIDs: []string{"3"}},
			},
			want: []string{"--dependency=afterok:1:2,afternotok:3", "--kill-on-invalid-dep=yes", script},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildSlurmSubmitArgs(tt.deps, script)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("buildSlurmSubmitArgs() = %v; want %v", got, tt.want)
			}
		})
	}
}

func TestSlurmReadsTheJobIDOfAParsableScript(t *testing.T) {
	for said, want := range map[string]string{
		"echo Submitted batch job 7": "7",
		"echo 7":                     "7",
		"echo 'SITE: 2 notes' >&2; echo '7;name'": "7",
		"echo 2; echo 7": "",
		"":               "",
	} {
		s := &slurmClient{sbatchBin: schedulertest.FakeTool(t, said), jobIDRe: regexp.MustCompile(`Submitted batch job (\d+)`)}
		id, err := s.Submit(context.Background(), "job.sbatch", nil)
		if id.String() != want || errors.Is(err, model.ErrJobIDUnknown) != (want == "") {
			t.Errorf("%q: id = %q, %v; want %q", said, id, err, want)
		}
	}
}
