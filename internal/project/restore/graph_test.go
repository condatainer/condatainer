package restore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// chainScheduler records what each job waits for, and refuses the job whose script name starts with refuse.
type chainScheduler struct {
	model.Client
	refuse string
	calls  []string
	after  int // added to the numbers of its jobs, which start at 101
}

func (s *chainScheduler) Kind() *model.Kind { return scheduler.KindOf(model.SchedulerSLURM) }

func (s *chainScheduler) Submit(_ context.Context, script string, deps []model.Dependency) (model.JobID, error) {
	name := filepath.Base(script)
	if s.refuse != "" && strings.HasPrefix(name, s.refuse) {
		return model.JobID{}, errors.New("queue closed")
	}
	s.calls = append(s.calls, fmt.Sprintf("%s %v", name[:strings.Index(name, "_")], deps))
	return model.JobID{Job: fmt.Sprint(100 + s.after + len(s.calls))}, nil
}

func (s *chainScheduler) States(_ context.Context, ids []model.JobID) (map[model.JobID]model.JobState, error) {
	states := map[model.JobID]model.JobState{}
	for _, id := range ids {
		states[id] = model.JobPending
	}
	return states, nil
}

// A refused job blocks what waits for it and nothing else, and gives its place back. The next restore submits the rest behind the jobs that are queued.
func TestRunSubmitsItsJobsAsOneGraph(t *testing.T) {
	root := projectRoot(t)
	const recipe = "#SBATCH --cpus-per-task=2\necho %s\n"
	tool := newArtifact(t, "tool/1.0", fmt.Sprintf(recipe, "tool"))
	index := newArtifact(t, "index/1.0", fmt.Sprintf(recipe, "index"), edge(tool))
	other := newArtifact(t, "zother/1.0", fmt.Sprintf(recipe, "zother"))
	l := lock.New()
	l.Pins["tool/1.0"] = pinOf(vendor(t, root, tool, fmt.Sprintf(recipe, "tool")))
	l.Pins["index/1.0"] = pinOf(vendor(t, root, index, fmt.Sprintf(recipe, "index")))
	l.Pins["zother/1.0"] = pinOf(vendor(t, root, other, fmt.Sprintf(recipe, "zother")))

	previous := scheduler.ActiveScheduler()
	t.Cleanup(func() { scheduler.SetActiveScheduler(previous) })
	runs := 0
	restore := func(refuse string) (*Report, []string) {
		t.Helper()
		sched := &chainScheduler{refuse: refuse, after: 100 * runs}
		runs++
		scheduler.SetActiveScheduler(sched)
		report, _ := Run(context.Background(), root, l, Options{lookup: nothingInstalled, SubmitJobs: true})
		return report, sched.calls
	}

	report, calls := restore("tool")
	if !reflect.DeepEqual(calls, []string{"zother--1.0 []"}) {
		t.Errorf("submitted %q, want the independent job alone", calls)
	}
	if len(report.Failures) != 1 || report.Failures[0].Name != "tool/1.0" || !strings.Contains(report.Failures[0].Reason, "queue closed") {
		t.Errorf("failures = %#v", report.Failures)
	}
	if len(report.Blocked) != 1 || report.Blocked[0].Name != "index/1.0" || report.Blocked[0].Cause != report.Failures[0].Artifact {
		t.Errorf("blocked = %#v", report.Blocked)
	}

	report, calls = restore("index")
	if !reflect.DeepEqual(calls, []string{"tool--1.0 []"}) || len(report.Submitted) != 2 {
		t.Errorf("submitted %q, %#v; want the tool, and the other one as queued", calls, report.Submitted)
	}

	report, calls = restore("")
	if !reflect.DeepEqual(calls, []string{"index--1.0 [{afterok [201]}]"}) || len(report.Submitted) != 3 {
		t.Errorf("submitted %q, want the index behind the queued tool", calls)
	}
	for _, s := range report.Submitted {
		if s.Name == "index/1.0" && !reflect.DeepEqual(s.DependsOn, []string{"201"}) || s.Queued != (s.Name != "index/1.0") {
			t.Errorf("submitted = %#v", s)
		}
	}
}

// nameLog records the message and the name of each record that has one.
type nameLog struct {
	slog.Handler
	lines *[]string
}

func (nameLog) Enabled(context.Context, slog.Level) bool { return true }

func (h nameLog) Handle(_ context.Context, r slog.Record) error {
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "name" {
			*h.lines = append(*h.lines, r.Message+" "+a.Value.String())
		}
		return true
	})
	return nil
}

// A job is submitted before a build that runs here, and a job after that build still waits for it.
func TestRunSubmitsBeforeALocalBuild(t *testing.T) {
	root := projectRoot(t)
	const heavy, light = "#SBATCH --cpus-per-task=2\necho a\n", "echo b\n"
	a := newArtifact(t, "a/1.0", heavy)
	b := newArtifact(t, "b/1.0", light)
	c := newArtifact(t, "c/1.0", heavy, edge(a))
	l := lock.New()
	l.Pins["a/1.0"] = pinOf(vendor(t, root, a, heavy))
	l.Pins["b/1.0"] = pinOf(vendor(t, root, b, light))
	l.Pins["c/1.0"] = pinOf(vendor(t, root, c, heavy))

	sched := &chainScheduler{}
	previous := scheduler.ActiveScheduler()
	scheduler.SetActiveScheduler(sched)
	t.Cleanup(func() { scheduler.SetActiveScheduler(previous) })
	var lines []string
	ctx := logging.WithLogger(context.Background(), slog.New(nameLog{lines: &lines}))
	// The local build fails, with no base to build on.
	report, _ := Run(ctx, root, l, Options{lookup: nothingInstalled, SubmitJobs: true})

	if want := []string{"a--1.0 []", "c--1.0 [{afterok [101]}]"}; !reflect.DeepEqual(sched.calls, want) {
		t.Errorf("submitted %q, want %q", sched.calls, want)
	}
	if len(report.Failures) != 1 || report.Failures[0].Name != "b/1.0" {
		t.Errorf("failures = %#v, want the local build alone", report.Failures)
	}
	submitted, built := slices.Index(lines, "Submitted scheduler job a/1.0"), slices.Index(lines, "Rebuilding from the lock b/1.0")
	if submitted < 0 || built < submitted {
		t.Errorf("a was not submitted before b was built: %q", lines)
	}
}

// A rebuild with no apptainer is refused before a job is submitted. A restore that rebuilds nothing never asks.
func TestRunNeedsAnApptainerOnlyToRebuild(t *testing.T) {
	refusal := errors.New("no apptainer")
	before := checkApptainer
	t.Cleanup(func() { checkApptainer = before })
	checkApptainer = func() error { return refusal }

	root := projectRoot(t)
	l := lock.New()
	if _, err := Run(context.Background(), root, l, Options{lookup: nothingInstalled}); err != nil {
		t.Errorf("a restore with nothing to rebuild = %v", err)
	}

	previous := scheduler.ActiveScheduler()
	t.Cleanup(func() { scheduler.SetActiveScheduler(previous) })
	sched := &chainScheduler{}
	scheduler.SetActiveScheduler(sched)
	const recipe = "#SBATCH --cpus-per-task=2\necho tool\n"
	l.Pins["tool/1.0"] = pinOf(vendor(t, root, newArtifact(t, "tool/1.0", recipe), recipe))
	if _, err := Run(context.Background(), root, l, Options{lookup: nothingInstalled, SubmitJobs: true}); !errors.Is(err, refusal) || len(sched.calls) != 0 {
		t.Errorf("err = %v with %q submitted, want the refusal and no job", err, sched.calls)
	}
}
