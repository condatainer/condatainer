package lsf

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/scheduler/schedulertest"
)

func TestParseLsfVersion(t *testing.T) {
	for out, want := range map[string]string{
		"IBM Spectrum LSF 10.1.0.0 build 602464, May 13 2025\nCopyright IBM Corp. 1992, 2016.\n\n  binary type: linux3.10": "10.1.0.0",
		"Platform LSF 9.1.3.0, Jul 04 2014\nCopyright":                                                                     "9.1.3.0",
		"something else\nmore": "something else",
	} {
		if got := parseLsfVersion(out); got != want {
			t.Errorf("version = %q, want %q", got, want)
		}
	}
}

func TestLsfJobIDs(t *testing.T) {
	schedulertest.CheckJobIDs(t, Kind, "647", "647[2]", "647[10]", "", "abc", "647[]", "647_2", "647.2", "647[1-3]")
}

func TestLsfToolFailureIsNoAnswer(t *testing.T) {
	schedulertest.CheckNoAnswer(t, Kind, "bjobs", "bkill")
}

// --- LSF --------------------------------------------------------------------

func TestBuildLsfDepCondition(t *testing.T) {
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
			name: "afterok → done()",
			deps: []model.Dependency{{Type: model.DependencyAfterOK, JobIDs: []string{"123"}}},
			want: "done(123)",
		},
		{
			name: "afternotok → exit()",
			deps: []model.Dependency{{Type: model.DependencyAfterNotOK, JobIDs: []string{"456"}}},
			want: "exit(456)",
		},
		{
			name: "afterany → ended()",
			deps: []model.Dependency{{Type: model.DependencyAfterAny, JobIDs: []string{"789"}}},
			want: "ended(789)",
		},
		{
			name: "afterok multiple IDs (separate done() per ID)",
			deps: []model.Dependency{{Type: model.DependencyAfterOK, JobIDs: []string{"1", "2", "3"}}},
			want: "done(1) && done(2) && done(3)",
		},
		{
			name: "mixed types",
			deps: []model.Dependency{
				{Type: model.DependencyAfterOK, JobIDs: []string{"100", "101"}},
				{Type: model.DependencyAfterNotOK, JobIDs: []string{"200"}},
				{Type: model.DependencyAfterAny, JobIDs: []string{"300"}},
			},
			want: "done(100) && done(101) && exit(200) && ended(300)",
		},
		{
			name: "afternotok and afterany only",
			deps: []model.Dependency{
				{Type: model.DependencyAfterNotOK, JobIDs: []string{"10"}},
				{Type: model.DependencyAfterAny, JobIDs: []string{"20"}},
			},
			want: "exit(10) && ended(20)",
		},
		{
			name: "unknown type defaults to done()",
			deps: []model.Dependency{{Type: "unknown", JobIDs: []string{"99"}}},
			want: "done(99)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildLsfDepCondition(tt.deps)
			if got != tt.want {
				t.Errorf("buildLsfDepCondition() = %q; want %q", got, tt.want)
			}
		})
	}
}

// --- LSF submit args (-ti) -------------------------------------------------------

func TestBuildLsfArgs(t *testing.T) {
	tests := []struct {
		name string
		deps []model.Dependency
		want []string
	}{
		{
			name: "no deps — no -ti",
			deps: nil,
			want: nil,
		},
		{
			name: "empty deps — no -ti",
			deps: []model.Dependency{},
			want: nil,
		},
		{
			name: "dep with no IDs — no -ti",
			deps: []model.Dependency{{Type: model.DependencyAfterOK, JobIDs: nil}},
			want: nil,
		},
		{
			name: "afterok dep — includes -ti",
			deps: []model.Dependency{{Type: model.DependencyAfterOK, JobIDs: []string{"123"}}},
			want: []string{"-w", "done(123)", "-ti"},
		},
		{
			name: "mixed deps — includes -ti",
			deps: []model.Dependency{
				{Type: model.DependencyAfterOK, JobIDs: []string{"100"}},
				{Type: model.DependencyAfterNotOK, JobIDs: []string{"200"}},
				{Type: model.DependencyAfterAny, JobIDs: []string{"300"}},
			},
			want: []string{"-w", "done(100) && exit(200) && ended(300)", "-ti"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildLsfArgs(tt.deps)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("buildLsfArgs() = %v; want %v", got, tt.want)
			}
		})
	}
}

func TestLsfSubmitAsksForTheJobID(t *testing.T) {
	t.Setenv("BSUB_QUIET", "Y")
	script := filepath.Join(t.TempDir(), "job.lsf")
	if err := os.WriteFile(script, []byte("#BSUB -J seven\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := &lsfClient{jobIDRe: regexp.MustCompile(`Job <(\d+)> is submitted`),
		bsubBin: schedulertest.FakeTool(t, `read -r line; [ -n "$BSUB_QUIET" ] || [ "$line" != "#BSUB -J seven" ] || echo "Job <7> is submitted to queue <normal>."`)}
	if id, err := l.Submit(context.Background(), script, nil); err != nil || id.String() != "7" {
		t.Errorf("id = %q, %v; want 7", id, err)
	}
}
