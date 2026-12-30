package pbs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/scheduler/schedulertest"
)

// qsub says the same for any -J it refuses, so the limit is named only when the script has one.
func TestPbsRefusesAnArray(t *testing.T) {
	dir := t.TempDir()
	qsub, script := filepath.Join(dir, "qsub"), filepath.Join(dir, "j.pbs")
	if err := os.WriteFile(qsub, []byte("#!/bin/sh\necho 'qsub: illegal -J value' >&2\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for line, limit := range map[string]bool{"-J 1-5%2": true, "-J 1-12%3": true, "-J 5-1": false, "-J 5-1%2": false, "-J 1-1%2": false} {
		if err := os.WriteFile(script, []byte("#!/bin/bash\n#PBS "+line+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := newPbsClient(qsub).Submit(context.Background(), script, nil)
		var refused *model.SubmissionError
		if errors.Is(err, model.ErrArrayLimitUnsupported) != limit || errors.As(err, &refused) == limit {
			t.Errorf("%s: err = %v, want the limit named: %v", line, err, limit)
		}
	}
}

func TestPbsJobIDIsReadApartFromNotes(t *testing.T) {
	for said, want := range map[string]string{
		"echo 123.server":    "123.server",
		"echo '123[].srv-1'": "123[].srv-1",
		"echo 'qsub: 2 nodes were added' >&2; echo 7.server; echo '3 credits left'": "7.server",
	} {
		id, err := (&pbsClient{qsubBin: schedulertest.FakeTool(t, said)}).Submit(context.Background(), "job.pbs", nil)
		if err != nil || id.String() != want {
			t.Errorf("%s: id = %q, %v; want %q", said, id, err, want)
		}
	}
	_, err := (&pbsClient{qsubBin: schedulertest.FakeTool(t, "echo no job here")}).Submit(context.Background(), "job.pbs", nil)
	if !errors.Is(err, model.ErrJobIDParseFailed) {
		t.Errorf("no ID: error = %v, want ErrJobIDParseFailed", err)
	}
}

// --- PBS --------------------------------------------------------------------

func TestBuildPbsDepFlag(t *testing.T) {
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
			want: "-W depend=afterok:123",
		},
		{
			name: "single afternotok",
			deps: []model.Dependency{{Type: model.DependencyAfterNotOK, JobIDs: []string{"456"}}},
			want: "-W depend=afternotok:456",
		},
		{
			name: "single afterany",
			deps: []model.Dependency{{Type: model.DependencyAfterAny, JobIDs: []string{"789"}}},
			want: "-W depend=afterany:789",
		},
		{
			name: "afterok multiple IDs (colon-separated)",
			deps: []model.Dependency{{Type: model.DependencyAfterOK, JobIDs: []string{"1", "2", "3"}}},
			want: "-W depend=afterok:1:2:3",
		},
		{
			name: "mixed types",
			deps: []model.Dependency{
				{Type: model.DependencyAfterOK, JobIDs: []string{"100", "101"}},
				{Type: model.DependencyAfterNotOK, JobIDs: []string{"200"}},
				{Type: model.DependencyAfterAny, JobIDs: []string{"300"}},
			},
			want: "-W depend=afterok:100:101,afternotok:200,afterany:300",
		},
		{
			name: "afternotok and afterany only",
			deps: []model.Dependency{
				{Type: model.DependencyAfterNotOK, JobIDs: []string{"10"}},
				{Type: model.DependencyAfterAny, JobIDs: []string{"20"}},
			},
			want: "-W depend=afternotok:10,afterany:20",
		},
		{
			name: "PBS job IDs with host suffix",
			deps: []model.Dependency{{Type: model.DependencyAfterOK, JobIDs: []string{"12345.host.example.com"}}},
			want: "-W depend=afterok:12345.host.example.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildPbsDepFlag(tt.deps)
			if got != tt.want {
				t.Errorf("buildPbsDepFlag() = %q; want %q", got, tt.want)
			}
		})
	}
}

// Jobs 1 and 2 have ended, 3 runs, 4 has no record, and 5 gets no answer.
func TestPbsDependencyOnAnEndedJob(t *testing.T) {
	dir := t.TempDir()
	for name, script := range map[string]string{
		"qstat": `case "$*" in
"-f 1" | "-f 2") echo "qstat: Job has finished" >&2; exit 35 ;;
"-x -f 1") printf 'job_state = F\nExit_status = 0\n' ;;
"-x -f 2") printf 'job_state = F\nExit_status = 1\n' ;;
"-f 3") echo 'job_state = R' ;;
"-f 4") echo "qstat: Unknown Job Id 4" >&2; exit 153 ;;
*) echo "cannot connect" >&2; exit 255 ;;
esac`,
		"qsub": `echo "$*" >"` + dir + `/args"; echo 9.srv`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		dep     model.Dependency
		args    string // what qsub is given
		refused bool
	}{
		{model.Dependency{Type: model.DependencyAfterOK, JobIDs: []string{"1"}}, "j.pbs", false},
		{model.Dependency{Type: model.DependencyAfterOK, JobIDs: []string{"1", "3"}}, "-W depend=afterok:3 j.pbs", false},
		{model.Dependency{Type: model.DependencyAfterOK, JobIDs: []string{"3", "2"}}, "", true},
		{model.Dependency{Type: model.DependencyAfterNotOK, JobIDs: []string{"2"}}, "j.pbs", false},
		{model.Dependency{Type: model.DependencyAfterNotOK, JobIDs: []string{"1"}}, "", true},
		{model.Dependency{Type: model.DependencyAfterAny, JobIDs: []string{"1", "2"}}, "j.pbs", false},
		{model.Dependency{Type: model.DependencyAfterAny, JobIDs: []string{"4"}}, "", true},
		{model.Dependency{Type: model.DependencyAfterOK, JobIDs: []string{"5"}}, "-W depend=afterok:5 j.pbs", false},
	} {
		os.Remove(filepath.Join(dir, "args"))
		_, err := newPbsClient(filepath.Join(dir, "qsub")).Submit(context.Background(), "j.pbs", []model.Dependency{c.dep})
		args, _ := os.ReadFile(filepath.Join(dir, "args"))
		if errors.Is(err, model.ErrDependencyEnded) != c.refused || (err != nil) != c.refused || strings.TrimSpace(string(args)) != c.args {
			t.Errorf("%v: qsub %q, err %v; want %q, refused %v", c.dep, args, err, c.args, c.refused)
		}
	}
}

// The answers of qstat are those of PBS Pro 19.0.0 and OpenPBS 23.06.06.
func TestPbsStatesTellsAGoneJobFromNoAnswer(t *testing.T) {
	const finished = "echo 'qstat: 5.srv Job has finished, use -x or -H to obtain historical job information' >&2; exit 35"
	for _, c := range []struct {
		name, plain, history string
		want                 model.JobState
		answered             bool
	}{
		{"no record", "echo 'qstat: Unknown Job Id 5.srv' >&2; exit 153", "", model.JobNotFound, true},
		{"ended well", finished, "printf 'Job Id: 5.srv\n    job_state = F\n    Exit_status = 0\n'", model.JobSuccess, true},
		{"ended badly", finished, "printf 'Job Id: 5.srv\n    job_state = F\n    Exit_status = 1\n'", model.JobFailed, true},
		{"left the history meanwhile", finished, "echo 'qstat: Unknown Job Id 5.srv' >&2; exit 153", model.JobNotFound, true},
		{"server stopped", "echo 'qstat: cannot connect to server srv (errno=111)' >&2; exit 255", "", model.JobUnknown, false},
		{"the exit status without the words", "exit 153", "", model.JobUnknown, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			script := "#!/bin/sh\nif [ \"$1\" = -x ]; then\n" + c.history + "\nexit $?\nfi\n" + c.plain + "\n"
			for name, text := range map[string]string{"qsub": "#!/bin/sh\n", "qstat": script} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			state, err := model.StateOf(context.Background(), newPbsClient(filepath.Join(dir, "qsub")), "5.srv")
			if state != c.want || (err == nil) != c.answered {
				t.Errorf("state = %v, %v; want %v, answered %v", state, err, c.want, c.answered)
			}
		})
	}
}
