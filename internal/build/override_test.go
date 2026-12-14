package build

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/registry"
)

const secretLink = "https://mirror.example/token-abc123/genome.fa.gz"

func scratchFile(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParseInputOverride(t *testing.T) {
	file := scratchFile(t, "g.fa")
	t.Chdir(filepath.Dir(file))

	got, err := ParseInputOverride("human=" + secretLink)
	if err != nil || got != (InputOverride{Name: "human", Value: secretLink}) {
		t.Errorf("a link = %+v, %v", got, err)
	}
	got, err = ParseInputOverride("human=g.fa")
	if err != nil || got.Value != file {
		t.Errorf("a file = %+v, %v; want its absolute path", got, err)
	}
}

// A refusal names the input and what a value must be, and never holds the value: a link may carry a token.
func TestParseInputOverrideRefusalsHoldNoValue(t *testing.T) {
	for _, arg := range []string{
		"human=ftp://mirror.example/token-abc123/g.fa",
		"human=/no/such/token-abc123/file",
		"token-abc123",
		"1human=" + secretLink,
		"=" + secretLink,
	} {
		_, err := ParseInputOverride(arg)
		if err == nil {
			t.Errorf("%q was accepted", arg)
			continue
		}
		if strings.Contains(err.Error(), "token-abc123") {
			t.Errorf("the refusal of %q holds the value: %v", arg, err)
		}
	}
	if _, err := ParseInputOverrides([]string{"human=" + secretLink, "human=" + secretLink}); err == nil || strings.Contains(err.Error(), "token") {
		t.Errorf("a name given twice = %v, want a refusal without the value", err)
	}
}

// An override replaces url= and answers a prompt, and the answers left go to the asked inputs it did not answer.
func TestResolveInputsTakesTheOverrideFirst(t *testing.T) {
	declared := []recipe.Input{
		{Name: "gtf", URL: "https://example.invalid/a"},
		{Name: "crx", Prompt: "first"},
		{Name: "idx", Prompt: "second"},
	}
	got, err := resolveInputs(declared, map[string]string{
		"gtf": "https://mirror.example/a",
		"idx": "https://mirror.example/idx",
	}, []string{"https://vendor.invalid/one"})
	if err != nil {
		t.Fatal(err)
	}
	if got[0].URL != "https://mirror.example/a" || got[1].URL != "https://vendor.invalid/one" || got[2].URL != "https://mirror.example/idx" {
		t.Errorf("sources = %+v", got)
	}
	if _, err := resolveInputs(declared, map[string]string{"idx": "https://mirror.example/idx"}, nil); err == nil {
		t.Error("an asked input with no override and no answer was resolved")
	}
}

func TestIsOverrideLine(t *testing.T) {
	for line, want := range map[string]bool{
		"human=" + secretLink:                     true,
		"human_2=/data/g.fa":                      true,
		"https://mirror.example/a?x=1":            false,
		"/data/dir=odd/g.fa":                      false,
		"/data/g.fa":                              false,
		"=https://mirror.example/a":               false,
		"https://mirror.example/token=abc/genome": false,
		"1human=/data/g.fa":                       false,
	} {
		if got := IsOverrideLine(line); got != want {
			t.Errorf("IsOverrideLine(%q) = %v, want %v", line, got, want)
		}
	}
}

const genomeRecipe = "#INPUT: human arch=noarch url=https://example.invalid/g.fa\n#INPUT: crx arch=noarch prompt='Paste the link'\necho demo\n"

// A job reads the overrides of the inputs its build declares, then its answers. A name it does not declare stays out.
func TestJobInputHoldsOverridesThenAnswers(t *testing.T) {
	file := scratchFile(t, "g.fa")
	b := prebuiltObject(t, []byte(genomeRecipe), "origin.invalid/lab")
	b.inputAnswers = []string{"/data/crx.tar.gz"}
	ctx := WithInputOverrides(context.Background(), []InputOverride{
		{Name: "human", Value: file}, {Name: "other", Value: secretLink},
	})
	want := []string{"human=" + file, "/data/crx.tar.gz"}
	if got := b.jobInput(ctx); !reflect.DeepEqual(got, want) {
		t.Errorf("jobInput = %q, want %q", got, want)
	}
	if cmd := buildSchedulerCreateCommand([]string{"demo/1"}, nil, false, false, false, b.jobInput(ctx)); strings.Contains(cmd, file+" ") || !strings.Contains(cmd, "<< 'CNT_INPUTS_EOF'\nhuman="+file) {
		t.Errorf("the command line holds a value, or the heredoc lacks it:\n%s", cmd)
	}
	if lines := b.jobInput(context.Background()); !reflect.DeepEqual(lines, []string{"/data/crx.tar.gz"}) {
		t.Errorf("without overrides jobInput = %q", lines)
	}
}

// A build that takes an override is built from the bytes named, and no registry is asked.
func TestOverriddenInputMeansNoPrebuilt(t *testing.T) {
	oldResolve := resolvePrebuilt
	t.Cleanup(func() { resolvePrebuilt = oldResolve })
	asked := 0
	resolvePrebuilt = func(context.Context, string, string, registry.Address) (registry.Found, error) {
		asked++
		return registry.Found{}, registry.ErrNotFound
	}
	b := prebuiltObject(t, []byte(genomeRecipe), "origin.invalid/lab")

	if err := b.planPrebuilt(context.Background(), true); err != nil || asked == 0 {
		t.Fatalf("without an override: asked %d times, err %v; want a lookup", asked, err)
	}
	asked = 0
	ctx := WithInputOverrides(context.Background(), []InputOverride{{Name: "human", Value: secretLink}})
	if err := b.planPrebuilt(ctx, true); err != nil {
		t.Fatal(err)
	}
	step := b.PlannedStep(ctx)
	if asked != 0 || b.prebuilt.choice != prebuiltNone || step.NoRegistry != "an input was given with --input" {
		t.Errorf("asked %d times, choice %v, step %+v; want no lookup", asked, b.prebuilt.choice, step)
	}
	if len(step.Inputs) != 1 || step.Inputs[0] != (PlannedInput{Name: "human", Host: "mirror.example"}) {
		t.Errorf("planned inputs = %+v, want the host and never the link", step.Inputs)
	}
}

func TestPlannedInputOfAFileHasNoHost(t *testing.T) {
	file := scratchFile(t, "g.fa")
	b := prebuiltObject(t, []byte(genomeRecipe), "origin.invalid/lab")
	ctx := WithInputOverrides(context.Background(), []InputOverride{{Name: "human", Value: file}})
	if got := b.PlannedStep(ctx).Inputs; !reflect.DeepEqual(got, []PlannedInput{{Name: "human", File: true}}) {
		t.Errorf("planned inputs = %+v", got)
	}
}

func graphOf(ctx context.Context, objects ...*BuildObject) *BuildGraph {
	return &BuildGraph{ctx: ctx, order: objects}
}

func TestCheckInputOverrides(t *testing.T) {
	one := prebuiltObject(t, []byte(genomeRecipe), "origin.invalid/lab")
	other := prebuiltObject(t, []byte(genomeRecipe), "origin.invalid/lab")
	other.spec.Image.Name = "demo/2"
	with := func(names ...string) context.Context {
		var list []InputOverride
		for _, n := range names {
			list = append(list, InputOverride{Name: n, Value: secretLink})
		}
		return WithInputOverrides(context.Background(), list)
	}

	if err := graphOf(with("human"), one).CheckInputOverrides(); err != nil {
		t.Errorf("a declared name = %v", err)
	}
	err := graphOf(with("genome"), one).CheckInputOverrides()
	if err == nil || !strings.Contains(err.Error(), "no build in this command has an input called genome") || !strings.Contains(err.Error(), "crx, human") {
		t.Errorf("an unknown name = %v, want it refused with the declared names", err)
	}
	err = graphOf(with("human"), one, other).CheckInputOverrides()
	if err == nil || !strings.Contains(err.Error(), "demo/1") || !strings.Contains(err.Error(), "demo/2") {
		t.Errorf("a shared name = %v, want both builds named", err)
	}
	for _, e := range []error{
		graphOf(with("genome"), one).CheckInputOverrides(),
		graphOf(with("human"), one, other).CheckInputOverrides(),
	} {
		if e != nil && strings.Contains(e.Error(), "token-abc123") {
			t.Errorf("a refusal holds the value: %v", e)
		}
	}
	if err := graphOf(context.Background(), one).CheckInputOverrides(); err != nil {
		t.Errorf("no overrides = %v", err)
	}
}

func TestCheckInputOverridesWarnsOfAnInstalledBuild(t *testing.T) {
	b := prebuiltObject(t, []byte(genomeRecipe), "origin.invalid/lab")
	if err := os.WriteFile(b.tgt.Path, []byte("image"), 0o644); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	ctx := logging.WithLogger(context.Background(), slog.New(slog.NewTextHandler(&log, nil)))
	ctx = WithInputOverrides(ctx, []InputOverride{{Name: "human", Value: secretLink}})
	if err := graphOf(ctx, b).CheckInputOverrides(); err != nil {
		t.Fatal(err)
	}
	if out := log.String(); !strings.Contains(out, "--input human was not used: demo/1 is installed") || strings.Contains(out, "token-abc123") {
		t.Errorf("log = %q, want a warning without the value", out)
	}
}
