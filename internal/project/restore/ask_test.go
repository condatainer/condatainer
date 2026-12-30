package restore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/key"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/image/producer"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// askingArtifact vendors an artifact whose recipe asks for one source.
func askingArtifact(t *testing.T, root, name string, deps ...meta.Dependency) (meta.Manifest, string) {
	t.Helper()
	recipe := "#INPUT: rel arch=amd64,arm64 prompt='paste the release link'\necho " + name + "\n"
	manifest := newArtifact(t, name, recipe, deps...)
	manifest.Source.RequiresInput = true
	derived, err := key.Generate(manifest, key.Sources{meta.RecipeFileName: []byte(recipe)})
	if err != nil {
		t.Fatal(err)
	}
	manifest.Keys = derived.Keys()
	return manifest, vendor(t, root, manifest, recipe)
}

func stepNamed(t *testing.T, plan *Plan, name string) Step {
	t.Helper()
	i := slices.IndexFunc(plan.Steps, func(s Step) bool { return s.Name == name })
	if i < 0 {
		t.Fatalf("steps = %#v, want %s", plan.Steps, name)
	}
	return plan.Steps[i]
}

// A rebuild over a skipped one is not attempted, and a build dependency only it would have used is left out.
func TestComputeSkipsWhatIsOverASkippedStep(t *testing.T) {
	root := projectRoot(t)
	asked, _ := askingArtifact(t, root, "cellranger/9.0.1")
	tool := newArtifact(t, "tool/1.0", "echo tool\n")
	vendor(t, root, tool, "echo tool\n")
	index := newArtifact(t, "grch38/ref", "echo index\n", edge(asked), edge(tool))
	indexPath := vendor(t, root, index, "echo index\n")
	other := newArtifact(t, "star/2.7.11b", "echo star\n")
	otherPath := vendor(t, root, other, "echo star\n")

	l := lock.New()
	l.Pins["grch38/ref"] = pinOf(indexPath)
	l.Pins["star/2.7.11b"] = pinOf(otherPath)

	plan := Compute(root, l, Options{lookup: nothingInstalled})
	if !plan.Runnable() || plan.Complete() {
		t.Fatalf("runnable, complete = %v, %v: %v", plan.Runnable(), plan.Complete(), plan.AllProblems())
	}
	cause := stepNamed(t, plan, "cellranger/9.0.1")
	if len(cause.Problems) != 1 {
		t.Errorf("asking step = %#v, want its own problem", cause)
	}
	if step := stepNamed(t, plan, "grch38/ref"); step.Cause != cause.Artifact || len(step.Problems) != 0 {
		t.Errorf("dependent = %#v, want it skipped for %s", step, cause.Artifact)
	}
	if step := stepNamed(t, plan, "star/2.7.11b"); step.Skipped() {
		t.Errorf("unrelated step = %#v, want it attempted", step)
	}
	if len(plan.Steps) != 3 || plan.Work() != 1 {
		t.Errorf("steps = %#v, want the other build dependency left out", plan.Steps)
	}
}

// A rebuild runs over the project's root, so a skipped root skips it.
func TestComputeSkipsRebuildsOverASkippedRoot(t *testing.T) {
	root := projectRoot(t)
	_, basePath := askingArtifact(t, root, "ubuntu24/base")
	app := newArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, "echo star\n")

	l := lock.New()
	l.Pins[lock.BaseKey] = pinOf(basePath)
	l.Pins["star/2.7.11b"] = pinOf(appPath)

	plan := Compute(root, l, Options{lookup: nothingInstalled})
	if step := stepNamed(t, plan, "star/2.7.11b"); step.Cause != basePath {
		t.Errorf("step = %#v, want it skipped for the root", step)
	}
	if plan := Compute(root, l, Options{lookup: installed("ubuntu24/base")}); !plan.Complete() {
		t.Errorf("an installed root skipped something: %v", plan.AllProblems())
	}
}

// A skipped step leaves the others to be restored, and the restore is incomplete.
func TestRunRestoresPastASkippedStep(t *testing.T) {
	root := projectRoot(t)
	env := frozenEnv(t, root)
	app := newArtifact(t, "star/2.7.11b", "echo star\n")
	appPath := vendor(t, root, app, "echo star\n")

	l := lock.New()
	l.Pins[lock.PathPrefix+"overlays/env.sqf"] = pinOf(env)
	l.Pins["star/2.7.11b"] = pinOf(appPath)

	report, err := Run(context.Background(), root, l, Options{lookup: installed("star/2.7.11b"), lookupAt: missingAt})
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("err = %v, want ErrIncomplete", err)
	}
	if len(report.Results) != 1 || report.Results[0].Name != "star/2.7.11b" {
		t.Errorf("results = %#v, want the other overlay", report.Results)
	}
	if len(report.Problems) != 1 || len(report.Failures) != 0 || report.Complete() {
		t.Errorf("report = %#v, want one skipped step", report)
	}
}

// Every rebuild is asked before any runs. An unusable reply skips that one, and nothing over it is asked.
func TestAskPutsEveryQuestionBeforeAnything(t *testing.T) {
	root := projectRoot(t)
	first, firstPath := askingArtifact(t, root, "cellranger/9.0.1")
	_, overPath := askingArtifact(t, root, "grch38/ref", edge(first))
	_, otherPath := askingArtifact(t, root, "spaceranger/3.0")

	l := lock.New()
	l.Pins["cellranger/9.0.1"] = pinOf(firstPath)
	l.Pins["grch38/ref"] = pinOf(overPath)
	l.Pins["spaceranger/3.0"] = pinOf(otherPath)

	var asked []string
	opts := Options{lookup: nothingInstalled, Ask: func(_ context.Context, name string, prompts []string) ([]string, error) {
		asked = append(asked, name)
		if len(prompts) != 1 || prompts[0] != "paste the release link" {
			t.Errorf("prompts = %q", prompts)
		}
		if name == "cellranger/9.0.1" {
			return []string{""}, nil
		}
		return []string{"https://vendor.invalid/rel.tar.gz"}, nil
	}}
	plan := Compute(root, l, opts)
	if !plan.Complete() || len(asked) != 0 {
		t.Fatalf("planning: problems = %v, asked = %v", plan.AllProblems(), asked)
	}

	plan, answered, err := ask(context.Background(), root, l, opts)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(asked)
	if !slices.Equal(asked, []string{"cellranger/9.0.1", "spaceranger/3.0"}) {
		t.Errorf("asked = %v, want nothing over the unanswered one", asked)
	}
	if got := strings.Join(plan.AllProblems(), "\n"); !strings.Contains(got, "cellranger/9.0.1: an answer must be") {
		t.Errorf("problems = %q", got)
	}
	if step := stepNamed(t, plan, "grch38/ref"); step.Cause != firstPath {
		t.Errorf("dependent = %#v, want it skipped", step)
	}
	if step := stepNamed(t, plan, "spaceranger/3.0"); step.Skipped() || len(answered.Answers[otherPath]) != 1 {
		t.Errorf("answered step = %#v, answers = %v", step, answered.Answers)
	}
}

// The plan is shown before the first question, with every rebuild that can still be answered in it.
func TestRunShowsThePlanBeforeItAsks(t *testing.T) {
	root := projectRoot(t)
	_, path := askingArtifact(t, root, "cellranger/9.0.1")
	l := lock.New()
	l.Pins["cellranger/9.0.1"] = pinOf(path)

	var events []string
	_, err := Run(context.Background(), root, l, Options{lookup: nothingInstalled,
		Show: func(plan *Plan) {
			events = append(events, "show")
			if step := stepNamed(t, plan, "cellranger/9.0.1"); step.Skipped() {
				t.Errorf("shown as skipped before it was asked: %v", plan.AllProblems())
			}
		},
		Ask: func(context.Context, string, []string) ([]string, error) {
			events = append(events, "ask")
			return []string{""}, nil
		}})
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("err = %v, want ErrIncomplete", err)
	}
	if !slices.Equal(events, []string{"show", "ask"}) {
		t.Errorf("events = %v", events)
	}
}

// A rebuild with scheduler directives is marked as a job's, when jobs may be submitted.
func TestMarkJobsMarksARebuildWithDirectives(t *testing.T) {
	root := projectRoot(t)
	recipe := "#SBATCH --mem=2G\necho star\n"
	path := vendor(t, root, newArtifact(t, "star/2.7.11b", recipe), recipe)
	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(path)

	previous := scheduler.ActiveScheduler()
	t.Cleanup(func() { scheduler.SetActiveScheduler(previous) })
	scheduler.SetActiveScheduler(runningScheduler{})

	for _, submits := range []bool{true, false} {
		opts := Options{lookup: nothingInstalled, SubmitJobs: submits}
		plan := Compute(root, l, opts)
		MarkJobs(context.Background(), root, plan, opts)
		if step := stepNamed(t, plan, "star/2.7.11b"); step.InJob != submits {
			t.Errorf("SubmitJobs=%v: InJob = %v", submits, step.InJob)
		}
	}
}

// runningScheduler is an installed scheduler outside any job, where every job asked about is running. Nothing else of it is reached.
type runningScheduler struct{ model.Client }

func (runningScheduler) Kind() *model.Kind {
	k := *scheduler.KindOf(model.SchedulerSLURM)
	k.JobID = func() string { return "" }
	return &k
}

func (runningScheduler) States(_ context.Context, ids []model.JobID) (map[model.JobID]model.JobState, error) {
	states := map[model.JobID]model.JobState{}
	for _, id := range ids {
		states[id] = model.JobRunning
	}
	return states, nil
}

// A rebuild another producer holds asks nothing, nor does a build dependency only it would use.
//   - With a scheduler it stays in the plan, to be waited on. Without one it is skipped.
func TestAskLeavesOutWhatIsAlreadyBeingBuilt(t *testing.T) {
	root := projectRoot(t)
	inner, _ := askingArtifact(t, root, "cellranger/9.0.1")
	_, overPath := askingArtifact(t, root, "grch38/ref", edge(inner))

	l := lock.New()
	l.Pins[lock.PathPrefix+"overlays/ref.sqf"] = pinOf(overPath)
	target := filepath.Join(root, "overlays", "ref.sqf")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	guard, err := producer.AcquireLocal(target)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release() //nolint:errcheck

	opts := Options{lookup: nothingInstalled, lookupAt: missingAt,
		Ask: func(_ context.Context, name string, _ []string) ([]string, error) {
			t.Errorf("%s was asked", name)
			return nil, nil
		}}

	plan, _, err := ask(context.Background(), root, l, opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(plan.AllProblems(), "\n"); !strings.Contains(got, "is being produced") || strings.Contains(got, "asks for input") {
		t.Errorf("with no scheduler: problems = %q", got)
	}
	if len(plan.Steps) != 1 {
		t.Errorf("steps = %#v, want the build dependency left out", plan.Steps)
	}

	previous := scheduler.ActiveScheduler()
	t.Cleanup(func() { scheduler.SetActiveScheduler(previous) })

	// A job's lock that no scheduler here can check holds the target too.
	guard.Handoff()
	if err := producer.Overwrite(producer.Path(target), producer.Info{Runner: "SLURM", JobID: "7"}); err != nil {
		t.Fatal(err)
	}
	scheduler.SetActiveScheduler(nil)
	t.Setenv("PATH", t.TempDir())
	plan, _, err = ask(context.Background(), root, l, opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(plan.AllProblems(), "\n"); !strings.Contains(got, "cannot verify job 7") || strings.Contains(got, "asks for input") {
		t.Errorf("with an unchecked job: problems = %q", got)
	}

	scheduler.SetActiveScheduler(runningScheduler{})
	opts.SubmitJobs = true

	plan, answered, err := ask(context.Background(), root, l, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Complete() || !answered.queued[stepKey(stepNamed(t, plan, "grch38/ref"))] {
		t.Errorf("with a scheduler: problems = %v, queued = %v", plan.AllProblems(), answered.queued)
	}
	if _, err := os.Stat(producer.Path(target)); err != nil {
		t.Errorf("the other producer's lock is gone: %v", err)
	}
}
