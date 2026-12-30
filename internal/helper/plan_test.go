package helper

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/runtime/mount"
)

// writePlanHelper writes a helper script whose header is lines, and returns its path.
// condaLists makes conda's channels list versions for every package, for one test.
func condaLists(t *testing.T, versions ...string) {
	t.Helper()
	old := conda.Versions
	conda.Versions = func(context.Context, string) ([]string, error) { return versions, nil }
	t.Cleanup(func() { conda.Versions = old })
}

func writePlanHelper(t *testing.T, lines string) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "demo")
	if err := os.WriteFile(script, []byte("#!/bin/bash\n#TIME: 1h\n"+lines), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

// A required parameter and a slot with no default are reported together, and the plan comes back with what was resolved.
func TestPlanRunReportsMissingParamsAndSlotsTogether(t *testing.T) {
	script := writePlanHelper(t, "#PARAM: auth values=github,microsoft desc=login\n#PARAM: theme default=dark desc=colors\n#SLOT: r choices=r/4.4,r/4.5 desc=R\n#SLOT: py default=python/3.12 desc=Python\n")
	plan, err := PlanRun(t.Context(), RunOptions{ScriptName: "demo", ScriptPath: script, CWD: t.TempDir(), NoSubmit: true})

	var missing *ErrMissingValues
	if !errors.As(err, &missing) || len(missing.Params) != 1 || missing.Params[0].Name != "auth" || len(missing.Slots) != 1 || missing.Slots[0].Name != "r" {
		t.Fatalf("err = %v, want auth and slot r missing", err)
	}
	var param *ErrMissingParam
	if !errors.As(err, &param) || !errors.Is(err, mount.ErrUnbound) {
		t.Errorf("err = %v: the parameter and the slot should each be found in it", err)
	}
	if plan == nil || plan.Params["theme"] != "dark" || plan.Spec == nil || plan.Spec.Time == 0 {
		t.Fatalf("plan = %+v, want the resolved parameters and resources beside the error", plan)
	}
	if len(plan.Slots) != 1 || plan.Slots[0].Binding.Name != "py" || plan.Slots[0].Path != "" {
		t.Errorf("Slots = %+v, want only py, bound and not yet resolved to a file", plan.Slots)
	}
}

// Only a parameter missing is still an *ErrMissingParam.
func TestPlanRunMissingParamAloneIsFoundAsErrMissingParam(t *testing.T) {
	script := writePlanHelper(t, "#PARAM: auth desc=login\n")
	_, err := PlanRun(t.Context(), RunOptions{ScriptName: "demo", ScriptPath: script, CWD: t.TempDir(), NoSubmit: true})
	var param *ErrMissingParam
	if !errors.As(err, &param) || errors.Is(err, mount.ErrUnbound) {
		t.Errorf("err = %v, want only the parameter missing", err)
	}
}

// A missing env overlay is refused before any overlay is built, so nothing is built for a run that cannot start.
func TestPlanRunRefusesAMissingEnvBeforeBuilding(t *testing.T) {
	script := writePlanHelper(t, "#ENV_PACKAGE: r-base min=4.4 max=4.5\n#ENV_PACKAGE: jupyterlab min=3\n#DEP: never-built/1\n")
	cwd := t.TempDir()
	_, err := PlanRun(t.Context(), RunOptions{ScriptName: "demo", ScriptPath: script, CWD: cwd, NoSubmit: true})

	var missing *ErrEnvMissing
	if !errors.As(err, &missing) {
		t.Fatalf("err = %v, want *ErrEnvMissing", err)
	}
	if want := filepath.Join(cwd, "env.img"); missing.Path != want || missing.Snapshot != "" {
		t.Errorf("Path, Snapshot = %q, %q; want %q and none", missing.Path, missing.Snapshot, want)
	}
	if len(missing.Packages) != 2 || missing.Packages[0].State != PackageAbsent || missing.Packages[1].Package.Name != "jupyterlab" {
		t.Errorf("Packages = %+v, want both packages, absent, in the order written", missing.Packages)
	}
}

// A relative environment overlay, as a reused run records it, is read from the run's folder and not from the caller's.
func TestPlanRunReadsARelativeEnvFromTheRunsFolder(t *testing.T) {
	script := writePlanHelper(t, "#ENV_REQUIRED:\n#PARAM: auth desc=login\n")
	cwd := t.TempDir()
	plan, err := PlanRun(t.Context(), RunOptions{ScriptName: "demo", ScriptPath: script, CWD: cwd, EnvImg: "sub/my.img", NoSubmit: true})
	if plan == nil {
		t.Fatal(err)
	}
	if want := filepath.Join(cwd, "sub", "my.img"); plan.Options.EnvImg != want {
		t.Errorf("EnvImg = %q, want %q", plan.Options.EnvImg, want)
	}
}

// A missing slot and a missing env are found together, so one table shows both.
func TestPlanRunReportsAMissingEnvBesideMissingValues(t *testing.T) {
	script := writePlanHelper(t, "#SLOT: r choices=r/4.4,r/4.5 desc=R\n#ENV_PACKAGE: r-base min=4.4\n")
	_, err := PlanRun(t.Context(), RunOptions{ScriptName: "demo", ScriptPath: script, CWD: t.TempDir(), NoSubmit: true})
	var values *ErrMissingValues
	var env *ErrEnvMissing
	if !errors.As(err, &values) || values.Env == nil || !errors.As(err, &env) || len(env.Packages) != 1 {
		t.Errorf("err = %v, want slot r missing and the missing env together", err)
	}
	if strings.Contains(err.Error(), "env") {
		t.Errorf("Error() = %q, want only the missing values", err)
	}
}

// A slot given on the command line stays in the plan beside an env refusal, with the value that was asked for.
func TestPlanRunKeepsAGivenSlotBesideAnEnvRefusal(t *testing.T) {
	script := writePlanHelper(t, "#SLOT: r choices=r/4.4,r/4.5 desc=R\n#ENV_PACKAGE: r-base min=4.4\n")
	plan, err := PlanRun(t.Context(), RunOptions{ScriptName: "demo", ScriptPath: script, CWD: t.TempDir(), NoSubmit: true, Slots: []string{"r=r/4.4"}})
	var missing *ErrEnvMissing
	if !errors.As(err, &missing) {
		t.Fatalf("err = %v, want *ErrEnvMissing", err)
	}
	if len(plan.Slots) != 1 || plan.Slots[0].Binding.Name != "r" || plan.Slots[0].Binding.Requested != "r/4.4" {
		t.Errorf("Slots = %+v, want r as asked for", plan.Slots)
	}
}

// A helper that needs an env overlay but names no package has none to list.
func TestPlanRunEnvRequiredWithoutPackagesListsNone(t *testing.T) {
	script := writePlanHelper(t, "#ENV_REQUIRED:\n")
	_, err := PlanRun(t.Context(), RunOptions{ScriptName: "demo", ScriptPath: script, CWD: t.TempDir(), NoSubmit: true})
	var missing *ErrEnvMissing
	if !errors.As(err, &missing) || len(missing.Packages) != 0 {
		t.Errorf("err = %v, want *ErrEnvMissing with no packages", err)
	}
}

// Each package is listed with its state, the satisfied ones too.
func TestPackageStatusesListsEveryPackage(t *testing.T) {
	pkgs := []helperscript.Package{
		{Name: "r-base", Min: "4.4", Max: "4.5"},
		{Name: "jupyterlab", Min: "3"},
		{Name: "python"},
	}
	got := PackageStatuses(pkgs, map[string]string{"r-base": "4.3.1", "python": "3.12.2"})
	want := []PackageStatus{
		{Package: pkgs[0], Installed: "4.3.1", State: PackageOutside},
		{Package: pkgs[1], State: PackageAbsent},
		{Package: pkgs[2], Installed: "3.12.2", State: PackageOK},
	}
	for i := range want {
		if got[i].Package.Name != want[i].Package.Name || got[i].Installed != want[i].Installed || got[i].State != want[i].State {
			t.Errorf("status %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	msg := (&ErrMissingPackages{EnvImg: "env.img", Statuses: got}).Error()
	if !strings.Contains(msg, "r-base 4.3.1 (outside min=4.4 max=4.5)") || !strings.Contains(msg, "jupyterlab (not installed)") || strings.Contains(msg, "python") {
		t.Errorf("the message should name the packages that fall short, and only those:\n%s", msg)
	}
}

// A run that cannot be written to the history is running all the same, so the user is told its job.
func TestRecordRunWarnsWhenTheHistoryCannotBeWritten(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := os.MkdirAll(HistoryPath(), 0o755); err != nil { // a directory where the file belongs
		t.Fatal(err)
	}
	var out strings.Builder
	ctx := logging.WithLogger(t.Context(), slog.New(slog.NewTextHandler(&out, nil)))
	recordRun(ctx, &HelperRun{ID: "igv-1", JobID: "42"})
	if !strings.Contains(out.String(), "level=WARN") || !strings.Contains(out.String(), "igv-1 (job 42)") {
		t.Errorf("log = %q, want a warning that names the run and its job", out.String())
	}
}

// A missing optional overlay is skipped, and one the launch names is installed by the job.
func TestPlanRunInstallsANamedOptionalOverlay(t *testing.T) {
	condaLists(t, "1")
	script := writePlanHelper(t, "#DEP: never-built/1 optional=true\n")
	for _, named := range []bool{false, true} {
		opts := RunOptions{ScriptName: "demo", ScriptPath: script, CWD: t.TempDir(), NoSubmit: true}
		if named {
			opts.InstallOptional = []string{"never-built/1"}
		}
		plan, err := PlanRun(t.Context(), opts)
		if !named {
			if err != nil || len(plan.Prepare.Overlays) != 0 {
				t.Errorf("unnamed: overlays = %v, err = %v, want nothing to install", plan.Prepare.Overlays, err)
			}
			continue
		}
		if err != nil || !slices.Contains(plan.Prepare.Overlays, "never-built/1") || !slices.ContainsFunc(plan.Steps, func(s JobStep) bool { return strings.Contains(s.Line, "never-built/1") }) {
			t.Fatalf("named: overlays = %v, steps = %q, err = %v, want a step installing never-built/1", plan.Prepare.Overlays, plan.Steps, err)
		}
		if len(plan.Optional) != 1 || plan.Optional[0].Path != "never-built/1" {
			t.Errorf("named: optional = %+v, want it mounted", plan.Optional)
		}
	}
}

// A missing #DEP: with no version is installed as the release conda lists, required and optional alike.
func TestPlanRunNamesTheReleaseOfABareDependency(t *testing.T) {
	condaLists(t, "1.2", "1.3")
	script := writePlanHelper(t, "#DEP: cnt-test-need\n#DEP: cnt-test-extra optional=true\n")
	plan, err := PlanRun(t.Context(), RunOptions{ScriptName: "demo", ScriptPath: script, CWD: t.TempDir(), NoSubmit: true, InstallOptional: []string{"cnt-test-extra"}})
	if want := []string{"cnt-test-need/1.3", "cnt-test-extra/1.3"}; err != nil || !slices.Equal(plan.Prepare.Overlays, want) {
		t.Fatalf("overlays = %v, err = %v, want %v", plan.Prepare.Overlays, err, want)
	}
	if len(plan.Optional) != 1 || plan.Optional[0].Path != "cnt-test-extra/1.3" {
		t.Errorf("optional = %+v, want the release mounted", plan.Optional)
	}
}
