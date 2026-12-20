package helper

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/runtime/mount"
)

// writePlanHelper writes a helper script whose header is lines, and returns its path.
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
	err := &ErrMissingPackages{EnvImg: "env.img", Statuses: got}
	if names := err.Missing(); len(names) != 2 || names[0].Name != "r-base" || names[1].Name != "jupyterlab" {
		t.Errorf("Missing = %v, want r-base and jupyterlab", names)
	}
}
