package restore

import (
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/key"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
)

// buildStep is one plan entry, named so a partition case reads as a graph.
func buildStep(artifact string, direct bool, dependsOn ...string) Step {
	return Step{Artifact: artifact, Name: artifact, Action: ActionBuild,
		Direct: direct, DependsOn: dependsOn}
}

// declares marks the steps whose recipes carry scheduler directives.
func declares(names ...string) map[string]bool {
	out := map[string]bool{}
	for _, name := range names {
		out[artifactKey(name)] = true
	}
	return out
}

// transientSet marks the steps that are build dependencies of this restore.
func transientSet(steps []Step, opts Options) map[string]bool {
	out := map[string]bool{}
	for _, step := range steps {
		out[stepKey(step)] = isTransient(step, opts)
	}
	return out
}

func TestPartitionSubmitsOnlyStepsWithDirectives(t *testing.T) {
	steps := []Step{buildStep("light", true), buildStep("heavy", true)}
	submit, deferred := partition(steps, declares("heavy"), transientSet(steps, Options{}))

	if submit[artifactKey("light")] {
		t.Error("a step with no directives was submitted")
	}
	if !submit[artifactKey("heavy")] {
		t.Error("a step declaring directives was not submitted")
	}
	if len(deferred) != 0 {
		t.Errorf("nothing is a build dependency here, deferred = %v", deferred)
	}
}

func TestPartitionSubmitsWhateverWaitsOnASubmittedStep(t *testing.T) {
	// tool declares directives; report pins nothing of its own but cannot run
	// until tool exists.
	steps := []Step{buildStep("tool", true), buildStep("report", true, "tool")}
	submit, _ := partition(steps, declares("tool"), transientSet(steps, Options{}))

	if !submit[artifactKey("report")] {
		t.Error("a step waiting on a submitted dependency was left to run locally")
	}
}

func TestPartitionCarriesABuildDependencysDirectivesUp(t *testing.T) {
	// index is a build dependency: nothing pins it, so it is produced inside
	// whichever job builds genome. Its directives are what that job must use.
	steps := []Step{buildStep("index", false), buildStep("genome", true, "index")}
	submit, deferred := partition(steps, declares("index"), transientSet(steps, Options{}))

	if !submit[artifactKey("genome")] {
		t.Error("a heavy build dependency did not put its dependent in a job")
	}
	if submit[artifactKey("index")] {
		t.Error("a build dependency was given its own job")
	}
	if !deferred[artifactKey("index")] {
		t.Error("a build dependency of a submitted step was not left to that job")
	}
}

func TestPartitionCarriesDirectivesThroughAChainOfBuildDependencies(t *testing.T) {
	// Two levels of build dependency. The directives are at the bottom, and only
	// reach the top by being carried through the middle.
	steps := []Step{
		buildStep("bottom", false),
		buildStep("middle", false, "bottom"),
		buildStep("top", true, "middle"),
	}
	submit, deferred := partition(steps, declares("bottom"), transientSet(steps, Options{}))

	if !submit[artifactKey("top")] {
		t.Error("directives two levels down did not reach the pin")
	}
	for _, inline := range []string{"bottom", "middle"} {
		if !deferred[artifactKey(inline)] {
			t.Errorf("%s was not left to the job that needs it", inline)
		}
	}
}

func TestPartitionKeepsABuildDependencyALocalDependentStillNeeds(t *testing.T) {
	// shared feeds two dependents: one goes to a job, one stays here. The local
	// one needs it now, so it is produced now and the job rebuilds its own copy.
	steps := []Step{
		buildStep("shared", false),
		buildStep("queued", true, "shared"),
		buildStep("here", true, "shared"),
	}
	submit, deferred := partition(steps, declares("queued"), transientSet(steps, Options{}))

	if !submit[artifactKey("queued")] || submit[artifactKey("here")] {
		t.Fatalf("unexpected submission set: %v", submit)
	}
	if deferred[artifactKey("shared")] {
		t.Error("a build dependency a local step still opens was skipped")
	}
}

func TestPartitionGivesAKeptBuildDependencyItsOwnJob(t *testing.T) {
	// --keep-build-deps installs it, so it is an ordinary step: its own job, its
	// own directives, and an afterok edge into its dependent.
	steps := []Step{buildStep("index", false), buildStep("genome", true, "index")}
	opts := Options{KeepBuildDeps: true}
	submit, deferred := partition(steps, declares("index"), transientSet(steps, opts))

	if !submit[artifactKey("index")] {
		t.Error("a kept build dependency did not get its own job")
	}
	if !submit[artifactKey("genome")] {
		t.Error("the dependent of a submitted step was not submitted")
	}
	if len(deferred) != 0 {
		t.Errorf("nothing is discarded under --keep-build-deps, deferred = %v", deferred)
	}
}

func TestPartitionTreatsTwoDestinationsAsTwoJobs(t *testing.T) {
	first := buildStep("tool", true)
	first.Destination = "overlays/a.sqf"
	second := buildStep("tool", true)
	second.Destination = "overlays/b.sqf"
	steps := []Step{first, second}

	needs := map[string]bool{stepKey(first): true, stepKey(second): true}
	submit, _ := partition(steps, needs, transientSet(steps, Options{}))

	if !submit[stepKey(first)] || !submit[stepKey(second)] {
		t.Fatalf("each declared destination is one output and one job: %v", submit)
	}
	if len(submit) != 2 {
		t.Errorf("two destinations collapsed into %d job(s)", len(submit))
	}
}

func TestPartitionWaitsOnASubmittedPath(t *testing.T) {
	path := buildStep("tool", true)
	path.Destination = "overlays/tool.sqf"
	other := Step{Artifact: "tool", Destination: "b/tool.sqf", Direct: true, Action: ActionAdopt}
	index := buildStep("index", true, "tool")
	needs := map[string]bool{stepKey(path): true}
	if submit, _ := partition([]Step{path, index}, needs, map[string]bool{}); !submit[stepKey(index)] {
		t.Error("a build over a path its job has not written yet was kept here")
	}
	if submit, _ := partition([]Step{path, other, index}, needs, map[string]bool{}); submit[stepKey(index)] {
		t.Error("a build waits on a job for a file another path has")
	}
}

func TestWaitForNamesOnlySubmittedDependencies(t *testing.T) {
	j := &jobs{ids: map[string]string{"tool": "4001"}}
	step := buildStep("report", true, "installed", "tool")

	ids := j.waitFor(step)
	if len(ids) != 1 || ids[0] != "4001" {
		t.Fatalf("waitFor = %v, want just the submitted dependency's job", ids)
	}
	// Two steps of one HTCondor DAG share its ID.
	j.ids["report"] = "4001"
	if ids := j.waitFor(step); len(ids) != 0 {
		t.Errorf("waitFor = %v for a step in the same job", ids)
	}
}

func TestRestoreCommandCarriesThePolicyThatDecidedThePlan(t *testing.T) {
	step := Step{Artifact: "provenance/samtools-1.23.1-sha256-abc"}
	opts := Options{SkipPrebuilt: true, KeepBuildDeps: true, Replace: true, Layer: config.LayerUser}

	cmd := restoreCommand("/projects/rna", step, opts)
	for _, want := range []string{
		"--project '/projects/rna'",
		"--only 'provenance/samtools-1.23.1-sha256-abc'",
		"--no-prebuilt", "--keep-build-deps", "--replace", "--layer 'user'",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command %q is missing %q", cmd, want)
		}
	}
}

func TestAJobPublishesWhereItWasReserved(t *testing.T) {
	const root = "/projects/rna"
	inProject := root + "/cnt-lock/images/store/star--2.7@abc.sqf"
	if got := jobOptions(root, inProject, Options{}).Layer; got != config.LayerProject {
		t.Errorf("reserved in the project: layer %q", got)
	}
	if got := jobOptions(root, "/data/images/star--2.7.sqf", Options{}).Layer; got != "" {
		t.Errorf("reserved in a layer: layer %q", got)
	}
}

func TestRestoreCommandOmitsUnsetPolicy(t *testing.T) {
	cmd := restoreCommand("/projects/rna", Step{Artifact: "provenance/x"}, Options{})
	for _, unwanted := range []string{"--no-prebuilt", "--keep-build-deps", "--replace", "--layer"} {
		if strings.Contains(cmd, unwanted) {
			t.Errorf("command %q carries %q, which was not asked for", cmd, unwanted)
		}
	}
}

// build.always_submit calls for a job for a rebuild of a listed kind and for
// nothing else; a recipe's own directives still do, whatever its type.
func TestCallsForJobFollowsAlwaysSubmit(t *testing.T) {
	settingstest.OverrideList(t, "build.always_submit", "data")
	if !callsForJob(artifact.TypeData, nil) {
		t.Error("a data rebuild does not call for a job under data")
	}
	if callsForJob(artifact.TypeApp, nil) {
		t.Error("an app rebuild calls for a job under data")
	}
	settingstest.OverrideList(t, "build.always_submit", "all")
	if !callsForJob(artifact.TypeApp, nil) || !callsForJob(artifact.TypeOS, nil) {
		t.Error("a rebuild does not call for a job under all")
	}
	settingstest.OverrideList(t, "build.always_submit")
	if callsForJob(artifact.TypeData, nil) {
		t.Error("a data rebuild calls for a job with nothing listed")
	}
}

// A submitted rebuild repeats --usage when it was asked for, or when record_usage names create.
func TestRestoreCommandCarriesTheUsageFlag(t *testing.T) {
	step := Step{Artifact: "provenance/x"}
	if cmd := restoreCommand("/p", step, Options{}); strings.Contains(cmd, "--usage") {
		t.Errorf("nothing asked for: %q", cmd)
	}
	if cmd := restoreCommand("/p", step, Options{Usage: true}); !strings.Contains(cmd, " --usage") {
		t.Errorf("a typed flag: %q", cmd)
	}
	settingstest.OverrideList(t, "record_usage", "create")
	if cmd := restoreCommand("/p", step, Options{}); !strings.Contains(cmd, " --usage") {
		t.Errorf("record_usage names create: %q", cmd)
	}
}

// A rebuild over a submitted root is submitted too, and waits for it.
func TestPartitionWaitsOnASubmittedRoot(t *testing.T) {
	steps := []Step{
		{Artifact: "base", Action: ActionBuild, Direct: true},
		{Artifact: "app", Action: ActionBuild, Direct: true, Root: "base"},
	}
	submit, _ := partition(steps, map[string]bool{artifactKey("base"): true}, map[string]bool{})
	if !submit[artifactKey("app")] {
		t.Errorf("submit = %v, want the rebuild over the root", submit)
	}
	j := &jobs{ids: map[string]string{"base": "7"}}
	if got := j.waitFor(steps[1]); !slices.Equal(got, []string{"7"}) {
		t.Errorf("waitFor = %v, want the root's job", got)
	}
}

// A job reads its own answers and those of the build dependencies it produces, in plan order.
func TestJobAnswersCoverTheInlineBuildDependencies(t *testing.T) {
	steps := []Step{
		{Artifact: "deep", Action: ActionBuild},
		{Artifact: "kept", Action: ActionBuild, Direct: true},
		{Artifact: "mid", Action: ActionBuild, DependsOn: []string{"deep"}},
		{Artifact: "top", Action: ActionBuild, Direct: true, DependsOn: []string{"kept", "mid"}},
	}
	transient := map[string]bool{artifactKey("deep"): true, artifactKey("mid"): true}
	answers := map[string][]string{"deep": {"d"}, "kept": {"k"}, "mid": {"m"}, "top": {"t"}}

	got := jobAnswers(steps, transient, answers)
	if want := []string{"d", "m", "t"}; !slices.Equal(got[artifactKey("top")], want) {
		t.Errorf("top reads %v, want %v", got[artifactKey("top")], want)
	}
	if want := []string{"k"}; !slices.Equal(got[artifactKey("kept")], want) {
		t.Errorf("kept reads %v, want %v", got[artifactKey("kept")], want)
	}
}

// A vendored definition is read as one, from the entry's bytes: as a script, this recipe is refused for lacking an arm64 list.
func TestRecipeSpecsReadsAVendoredDefinition(t *testing.T) {
	def := "#TARGET: u/a/{{v}}\n#PH: v arch=amd64 values=1\n#INPUT: deb arch=noarch url=https://example.invalid/a.deb\n" +
		"Bootstrap: docker\nFrom: ubuntu:24.04\n%post\n  true\n"
	entry := &lock.Entry{Path: "os", Manifest: meta.Manifest{
		Name: "u/a/1", BuildType: meta.BuildTypeDef, Source: meta.Source{Files: []string{meta.RecipeFileName}},
	}, Sources: key.Sources{meta.RecipeFileName: []byte(def)}}
	specs, err := recipeSpecs(entry)
	if err != nil {
		t.Fatalf("recipeSpecs = %v", err)
	}
	if specs.ScriptPath != entry.Manifest.Name {
		t.Errorf("ScriptPath = %q, want the overlay's name, since no file was read", specs.ScriptPath)
	}
}
