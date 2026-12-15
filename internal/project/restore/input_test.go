package restore

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/project/lock"
)

const secretSource = "https://mirror.example/token-abc123/genome.fa.gz"

func linkOf(name string) build.InputOverride {
	return build.InputOverride{Name: name, Value: secretSource}
}

// downloadingArtifact vendors an artifact whose recipe downloads one file.
func downloadingArtifact(t *testing.T, root, name string) string {
	t.Helper()
	recipe := "#INPUT: genome arch=noarch url=https://example.invalid/g.fa\necho " + name + "\n"
	return vendor(t, root, newArtifact(t, name, recipe), recipe)
}

// An input named with --input answers the recipe's question, so a rebuild that asked is plannable with no terminal and no answers.
func TestInputAnswersAnAskedInput(t *testing.T) {
	root := projectRoot(t)
	_, path := askingArtifact(t, root, "cellranger/9.0.1")
	l := lock.New()
	l.Pins["cellranger/9.0.1"] = pinOf(path)

	if plan := Compute(root, l, Options{lookup: nothingInstalled}); plan.Complete() {
		t.Fatal("a rebuild that asks was planned with no answer")
	}
	plan := Compute(root, l, Options{lookup: nothingInstalled, Inputs: []build.InputOverride{linkOf("rel")}})
	if !plan.Complete() {
		t.Fatalf("problems: %v", plan.AllProblems())
	}
	if step := plan.Steps[0]; step.RequiresInput || !slices.Equal(step.Inputs, []string{"rel"}) {
		t.Errorf("step = %+v, want the input taken and nothing left to ask", step)
	}
}

// A recorded registry copy is not what --input asked for, so the artifact is rebuilt from the source named.
func TestInputRebuildsInsteadOfFetching(t *testing.T) {
	root := projectRoot(t)
	path := downloadingArtifact(t, root, "gencode/46")
	l := lock.New()
	l.Pins["gencode/46"] = pinOf(path)
	l.Remotes = map[string][]lock.Remote{path: {{Repository: "ghcr.io/x/y", ManifestDigest: "sha256:" + strings.Repeat("d", 64)}}}

	if plan := Compute(root, l, Options{lookup: nothingInstalled}); plan.Steps[0].Action != ActionFetch {
		t.Fatalf("without --input: %+v, want the registry copy", plan.Steps[0])
	}
	plan := Compute(root, l, Options{lookup: nothingInstalled, Inputs: []build.InputOverride{linkOf("genome")}})
	if !plan.Complete() || plan.Steps[0].Action != ActionBuild {
		t.Errorf("with --input: %+v, problems %v; want a rebuild", plan.Steps[0], plan.AllProblems())
	}
}

// A name no overlay of the plan declares is refused with the declared names, and a name two declare with both. The source is never in a refusal.
func TestInputNamesAreCheckedAgainstThePlan(t *testing.T) {
	root := projectRoot(t)
	one := downloadingArtifact(t, root, "gencode/46")
	l := lock.New()
	l.Pins["gencode/46"] = pinOf(one)

	plan := Compute(root, l, Options{lookup: nothingInstalled, Inputs: []build.InputOverride{linkOf("typo")}})
	got := strings.Join(plan.AllProblems(), "\n")
	if plan.Runnable() || !strings.Contains(got, "no overlay of this restore has an input called typo") || !strings.Contains(got, "The inputs are genome") || strings.Contains(got, "token-abc123") {
		t.Errorf("unknown name: %q", got)
	}

	l.Pins["gencode/47"] = pinOf(downloadingArtifact(t, root, "gencode/47"))
	plan = Compute(root, l, Options{lookup: nothingInstalled, Inputs: []build.InputOverride{linkOf("genome")}})
	got = strings.Join(plan.AllProblems(), "\n")
	if plan.Runnable() || !strings.Contains(got, "gencode/46") || !strings.Contains(got, "gencode/47") || strings.Contains(got, "token-abc123") {
		t.Errorf("shared name: %q", got)
	}

	narrowed := Compute(root, l, Options{lookup: nothingInstalled, Pins: []string{"gencode/46"}, Inputs: []build.InputOverride{linkOf("genome")}})
	if !narrowed.Runnable() {
		t.Errorf("restoring one overlay still refuses the name: %v", narrowed.AllProblems())
	}
}

// A job reads the --input lines of its own rebuild and of the build dependencies it produces itself, and nothing of another's.
func TestJobLinesCarryTheInputsOfWhatTheJobBuilds(t *testing.T) {
	steps := []Step{
		{Artifact: "dep", Name: "dep/1", Action: ActionBuild, Inputs: []string{"genome"}},
		{Artifact: "main", Name: "main/1", Action: ActionBuild, Inputs: []string{"index"}, DependsOn: []string{"dep"}},
		{Artifact: "other", Name: "other/1", Action: ActionBuild, Inputs: []string{"rel"}},
	}
	overrides := []build.InputOverride{{Name: "genome", Value: "https://m/g"}, {Name: "index", Value: "https://m/i"}, {Name: "rel", Value: "https://m/r"}}
	transient := map[string]bool{stepKey(steps[0]): true}
	got := jobLines(steps, transient, func(s Step) []string { return build.OverrideLines(inputsOf(s, overrides)) })
	if want := []string{"genome=https://m/g", "index=https://m/i"}; !slices.Equal(got[stepKey(steps[1])], want) {
		t.Errorf("main's job reads %q, want %q", got[stepKey(steps[1])], want)
	}
	if want := []string{"rel=https://m/r"}; !slices.Equal(got[stepKey(steps[2])], want) {
		t.Errorf("other's job reads %q, want %q", got[stepKey(steps[2])], want)
	}
}

// An input that no rebuild reads is a warning, and it holds no source.
func TestWarnUnusedInputsSaysWhyAndHoldsNoSource(t *testing.T) {
	var log bytes.Buffer
	ctx := logging.WithLogger(context.Background(), slog.New(slog.NewTextHandler(&log, nil)))
	plan := &Plan{Steps: []Step{{Name: "gencode/46", Action: ActionAdopt, Inputs: []string{"genome"}}}}
	warnUnusedInputs(ctx, plan, []build.InputOverride{linkOf("genome")})
	if out := log.String(); !strings.Contains(out, "--input genome was not used: gencode/46 is installed") || strings.Contains(out, "token-abc123") {
		t.Errorf("log = %q", out)
	}

	log.Reset()
	plan.Steps[0].Action = ActionBuild
	warnUnusedInputs(ctx, plan, []build.InputOverride{linkOf("genome")})
	if log.Len() != 0 {
		t.Errorf("a rebuild that reads the input warned: %q", log.String())
	}
}
