package helper

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/utils"
)

func TestEnvSteps(t *testing.T) {
	pinned := []helperscript.Package{{Name: "r-base", Pin: true}}
	vars := []meta.EnvVar{{Key: "R_LIBS_USER", Value: "/cnt_pkg/R/%v", Note: "R packages"}}
	const addVar = "SH CNTBIN _helper env-add /w/env.img 'R_LIBS_USER=/cnt_pkg/R/%v  ## R packages' || true"
	for name, tc := range map[string]struct {
		opts RunOptions
		want []string
	}{
		"no overlay": {RunOptions{}, nil},
		"no change":  {RunOptions{EnvImg: "/w/env.img"}, []string{addVar}},
		"create with packages": {
			RunOptions{EnvImg: "/w/env.img", EnvChange: &EnvChange{Create: true, SizeMB: 100, Packages: []string{"r-base>=4"}}},
			[]string{`SH if [ -e /w/env.img ]; then exec CNTBIN exec -w -o /w/env.img -- CNT env install -y 'r-base>=4'; else exec CNTBIN overlay create /w/env.img -s 100M -p small -- 'r-base>=4'; fi`, addVar, "exec -w -o /w/env.img -- bash -c 'mm pin add r-base'"},
		},
		"create outside the project": {
			RunOptions{EnvImg: "/w/env.img", NoProject: true, EnvChange: &EnvChange{Create: true, SizeMB: 100, Packages: []string{"jq"}}},
			[]string{`SH [ -e /w/env.img ] || exec CNTBIN overlay create /w/env.img -s 100M -p small`, addVar, "exec --no-project -w -o /w/env.img -- CNT env install -y jq", "exec --no-project -w -o /w/env.img -- bash -c 'mm pin add r-base'"},
		},
		"resize then add": {
			RunOptions{EnvImg: "/w/env.img", EnvChange: &EnvChange{SizeMB: 200, Packages: []string{"jq"}}},
			[]string{"overlay resize /w/env.img -s 200M", addVar, "exec -w -o /w/env.img -- CNT env install -y jq"},
		},
	} {
		var got []string
		for _, step := range envSteps("cnt", tc.opts, pinned, vars) {
			got = append(got, step.Line)
		}
		if len(got) != len(tc.want) {
			t.Errorf("%s: %q", name, got)
			continue
		}
		for i, want := range tc.want {
			script, isShell := strings.CutPrefix(want, "SH ")
			if isShell {
				script = strings.ReplaceAll(strings.Replace(script, "CNT env", container.BoundExecPath+" env", 1), "CNTBIN", "cnt")
				want = "sh -c " + utils.ShellWord(script)
			} else {
				want = "cnt " + strings.Replace(want, "CNT", container.BoundExecPath, 1)
			}
			if got[i] != want {
				t.Errorf("%s step %d = %q, want %q", name, i, got[i], want)
			}
		}
	}
}

func TestEnvChangeCheck(t *testing.T) {
	dir := t.TempDir()
	there, absent := filepath.Join(dir, "env.img"), filepath.Join(dir, "new.img")
	if err := os.WriteFile(there, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		change EnvChange
		img    string
		ok     bool
	}{
		"create":              {EnvChange{Create: true, SizeMB: 10}, absent, true},
		"create over a file":  {EnvChange{Create: true, SizeMB: 10}, there, false},
		"add":                 {EnvChange{Packages: []string{"conda-forge::jq=1.7"}}, there, true},
		"add to nothing":      {EnvChange{Packages: []string{"jq"}}, absent, false},
		"nothing to change":   {EnvChange{}, there, false},
		"a flag as a package": {EnvChange{Packages: []string{"--force"}}, there, false},
		"a snapshot":          {EnvChange{SizeMB: 10}, filepath.Join(dir, "env.sqf"), false},
	} {
		if err := tc.change.check(tc.img); (err == nil) != tc.ok {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestEnvChangeMeetsTheMissingPackages(t *testing.T) {
	lacking := &ErrMissingPackages{Statuses: []PackageStatus{
		{Package: helperscript.Package{Name: "r-base"}, State: PackageAbsent},
		{Package: helperscript.Package{Name: "jq"}, State: PackageOK},
	}}
	if err := (&EnvChange{Packages: []string{"conda-forge::r-base=4"}}).unmet(lacking); err != nil {
		t.Errorf("a planned package still counts as missing: %v", err)
	}
	for _, change := range []*EnvChange{nil, {Packages: []string{"jq"}}} {
		if err := change.unmet(lacking); err == nil {
			t.Errorf("%+v met a package it does not install", change)
		}
	}
}

// A step that fails ends the run with its exit code, names itself, and nothing after it runs.
func TestAFailedStepKeepsTheHelperFromStarting(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	exe := filepath.Join(dir, "cnt")
	script := "#!/bin/bash\ncase \"$1\" in\n_helper) [ $2 = pick-port ] && echo 1 || echo \"$*\" >> " + log + ";;\nfail) echo fail >> " + log + "; exit 7;;\n*) echo \"$1\" >> " + log + ";;\nesac\n"
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	body := buildHelperCommandBody(exe, "t-2", "t", dir, state, time.Hour, nil, nil, exe+" helper", nil, false, "",
		JobStep{"Doing the first", exe + " first"}, JobStep{"Installing `x`", exe + " fail"}, JobStep{"Doing the third", exe + " third"})
	cmd := exec.Command("bash", "-c", body)
	cmd.Env = append(os.Environ(), "TMPDIR="+dir)
	err := cmd.Run()

	data, _ := os.ReadFile(log)
	got := string(data)
	if err == nil || cmd.ProcessState.ExitCode() != 7 {
		t.Errorf("exit = %v", err)
	}
	if !strings.Contains(got, "first") || !strings.Contains(got, "done --exit-code 7") || strings.Contains(got, "third") || strings.Contains(got, "\nhelper") {
		t.Errorf("events:\n%s", got)
	}
	if !strings.Contains(got, "_helper message --level error Installing `x` failed. See Job Log.") || strings.Contains(got, "Setup done") {
		t.Errorf("messages:\n%s", got)
	}
}

// A message that cannot be written stops nothing.
func TestAFailedMessageDoesNotStopTheHelper(t *testing.T) {
	dir := t.TempDir()
	log, exe := filepath.Join(dir, "log"), filepath.Join(dir, "cnt")
	script := "#!/bin/bash\ncase \"$1 $2\" in\n\"_helper message\") exit 1;;\n\"_helper pick-port\") echo 1;;\n_helper*) ;;\n*) echo \"$1\" >> " + log + ";;\nesac\n"
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	body := buildHelperCommandBody(exe, "t-3", "t", dir, dir, time.Hour, nil, nil, exe+" helper", nil, false, "",
		JobStep{"Doing the first", exe + " first"})
	cmd := exec.Command("bash", "-c", body)
	cmd.Env = append(os.Environ(), "TMPDIR="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if got, err := os.ReadFile(log); err != nil || string(got) != "first\nhelper\n" {
		t.Errorf("ran %q, err = %v, want the step and the helper", got, err)
	}
}

// A job that runs again finds the overlay it created, and installs into it instead of creating over it.
func TestEnvStepsCreateRunsTwice(t *testing.T) {
	dir := t.TempDir()
	calls, exe := filepath.Join(dir, "calls"), filepath.Join(dir, "cnt")
	img := filepath.Join(dir, "my env.img")
	fake := "#!/bin/sh\necho \"$1 $2\" >> " + utils.ShellWord(calls) + "\n[ \"$2\" != create ] || touch \"$3\"\n"
	if err := os.WriteFile(exe, []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		change EnvChange
		want   string
	}{
		{EnvChange{Create: true, SizeMB: 10, Packages: []string{"jq"}}, "overlay create\nexec -w\n"},
		{EnvChange{Create: true, SizeMB: 10}, "overlay create\n"},
	} {
		os.Remove(img)
		os.Remove(calls)
		step := envSteps(exe, RunOptions{EnvImg: img, EnvChange: &tc.change}, nil, nil)[0].Line
		for range 2 {
			if out, err := exec.Command("sh", "-c", step).CombinedOutput(); err != nil {
				t.Fatalf("%s: %v: %s", step, err, out)
			}
		}
		if got, err := os.ReadFile(calls); err != nil || string(got) != tc.want {
			t.Errorf("packages %v: ran %q, err = %v, want %q", tc.change.Packages, got, err, tc.want)
		}
	}
}
