package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// launchPlan is a plan for a helper with a parameter and a slot, in the directory dir.
func launchPlan(t *testing.T, dir string) *helper.RunPlan {
	t.Helper()
	script := filepath.Join(t.TempDir(), "rstudio")
	text := "#!/bin/bash\n#TIME: 12h\n#PARAM: auth values=github,microsoft desc=login\n#SLOT: r choices=r/4.4,r/4.5 desc=R\n"
	if err := os.WriteFile(script, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	h, err := helperscript.Read(script)
	if err != nil {
		t.Fatal(err)
	}
	return &helper.RunPlan{
		Options: helper.RunOptions{ScriptName: "rstudio", CWD: dir},
		Header:  h,
		Spec:    &model.ResourceSpec{CpusPerRank: 4, MemPerNodeMB: 16 * 1024, Time: 12 * time.Hour},
	}
}

func printed(plan *helper.RunPlan, problem error, saved []string, width int) string {
	var out strings.Builder
	PrintLaunchSpec(&out, plan, problem, saved, width)
	return out.String()
}

// Every row is a resolved value, a saved one is marked, and a slot and a parameter carry their kind in the label.
func TestPrintLaunchSpecShowsEachResolvedValue(t *testing.T) {
	dir := t.TempDir()
	plan := launchPlan(t, dir)
	plan.Options.EnvImg = filepath.Join(dir, "env.img")
	plan.EnvVars = []meta.EnvVar{{Key: "R_LIBS_USER", Value: "/cnt_pkg/R/%v"}}
	plan.Params = map[string]string{"auth": "github"}
	plan.Slots = []helper.SlotMount{{Binding: mount.Binding{Decl: mount.Decl{Name: "r"}, Requested: "r/4.4"}, Name: "r/4.4.3"}}

	got := printed(plan, nil, []string{"cpu", "slot.r"}, 0)
	for _, want := range []string{
		"rstudio launch settings:\n",
		"  CPUs        4 (saved)\n",
		"  Memory      16G\n",
		"  Env         ./env.img\n",
		"  Job sets    R_LIBS_USER=/cnt_pkg/R/%v in env.img.env\n",
		"  Slot r      r/4.4.3 (saved)\n",
		"  Param auth  github\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Index(got, "Slot r") > strings.Index(got, "Param auth") {
		t.Errorf("a slot comes before a parameter:\n%s", got)
	}
}

// A missing value shows `missing` and its choices in its own row, and nothing else changes.
func TestPrintLaunchSpecShowsAMissingValueWithItsChoices(t *testing.T) {
	plan := launchPlan(t, t.TempDir())
	problem := &helper.ErrMissingValues{
		Params: plan.Header.Params,
		Slots:  []mount.Decl{{Name: "r", Choices: []string{"r/4.4", "r/4.5"}}},
	}
	got := printed(plan, problem, nil, 80)
	for _, want := range []string{
		"  Slot r      missing   r/4.4, r/4.5\n",
		"  Param auth  missing   github, microsoft\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

// An env overlay problem shows in the Env row.
func TestPrintLaunchSpecShowsTheEnvProblem(t *testing.T) {
	dir := t.TempDir()
	plan := launchPlan(t, dir)
	plan.Options.EnvImg = filepath.Join(dir, "env.img")
	for problem, want := range map[error]string{
		&helper.ErrEnvInUse{Path: plan.Options.EnvImg}:          "  Env        ./env.img in use\n",
		&helper.ErrEnvMissing{Path: plan.Options.EnvImg}:        "  Env        missing\n",
		&helper.ErrMissingPackages{EnvImg: plan.Options.EnvImg}: "  Env        ./env.img lacks packages\n",
		&helper.ErrMissingValues{Env: &helper.ErrEnvMissing{}}:  "  Env        missing\n",
	} {
		if got := printed(plan, problem, nil, 0); !strings.Contains(got, want) {
			t.Errorf("%T: want %q in:\n%s", problem, want, got)
		}
	}
}

// Stdin is read through one shared reader, so the answers go in one pipe, a line each. The last read finds it ended.
func TestConfirmStartReadsTheAnswer(t *testing.T) {
	r, w, _ := os.Pipe()
	old := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = old }()
	w.WriteString("\ny\nYes\nn\nno\n")
	w.Close()
	for i, want := range []bool{true, true, true, false, false, false} {
		if got, err := ConfirmStart(t.Context()); err != nil || got != want {
			t.Errorf("answer %d: %v, %v; want %v", i, got, err, want)
		}
	}
}

func TestNumberChoices(t *testing.T) {
	for n, want := range map[int]string{1: "1", 2: "1/2", 3: "1-3", 12: "1-12"} {
		if got := numberChoices(n); got != want {
			t.Errorf("numberChoices(%d) = %q, want %q", n, got, want)
		}
	}
}
