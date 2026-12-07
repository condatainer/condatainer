package helper

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A #BIND: line reaches exec --bind with only its variables filled in by the job script. One that is unset or empty fails the command, naming it.
func TestHelperBindsFillInTheJobScript(t *testing.T) {
	script := filepath.Join(t.TempDir(), "script")
	if err := os.WriteFile(script, []byte("#!/bin/bash\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const line = `$CNT_T_A/my data:/d$CNT_T_B`
	cmd, err := buildCondatainerCmd(RunOptions{ScriptPath: script, ExtraBinds: []string{line}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "--bind " + shellQuoteVars(line); !strings.Contains(cmd, want) {
		t.Errorf("command lacks %s:\n%s", want, cmd)
	}

	run := func(word string, env ...string) (string, error) {
		bash := exec.Command("bash", "-c", `printf %s `+word)
		bash.Env = env
		out, err := bash.CombinedOutput()
		return string(out), err
	}
	if out, err := run(shellQuoteVars(line), "CNT_T_A=/r", "CNT_T_B=$(touch x)"); err != nil || out != "/r/my data:/d$(touch x)" {
		t.Errorf("filled in = %q, %v", out, err)
	}
	for _, text := range []string{"/plain:/p", "it's:/x", "/a b:/c", ""} {
		if out, err := run(shellQuoteVars(text)); err != nil || out != text {
			t.Errorf("%q printed as %q, %v", text, out, err)
		}
	}
	for _, env := range [][]string{{"CNT_T_A=/r"}, {"CNT_T_A=/r", "CNT_T_B="}} {
		if out, err := run(shellQuoteVars(line), env...); err == nil || !strings.Contains(out, "CNT_T_B") {
			t.Errorf("env %v: %q, %v, want it to fail naming CNT_T_B", env, out, err)
		}
	}
}

// The job script creates the host paths under the state and temp directories, and no other.
func TestHelperJobScriptCreatesBindDirs(t *testing.T) {
	root := t.TempDir()
	state, tmp := filepath.Join(root, "state dir"), filepath.Join(root, "tmp")
	lines := bindDirLines([]string{
		"$CNT_HELPER_STATE_DIR/logs:/logs",
		"${CNT_HELPER_TMPDIR}/$CNT_T_SET/run::rw",
		"$CNT_HELPER_STATE_DIR/$CNT_T_UNSET/x:/x",
		"$CNT_T_ROOT/other:/other",
		root + "/literal",
		"$CNT_HELPER_STATE_DIR-beside:/beside",
	})
	bash := exec.Command("bash", "-ec", strings.Join(append(lines, "true"), "\n"))
	bash.Env = []string{"PATH=" + os.Getenv("PATH"), "CNT_HELPER_STATE_DIR=" + state, "CNT_HELPER_TMPDIR=" + tmp,
		"CNT_T_SET=s", "CNT_T_ROOT=" + root}
	if out, err := bash.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	var made []string
	err := filepath.WalkDir(root, func(path string, _ os.DirEntry, err error) error {
		if rel, _ := filepath.Rel(root, path); rel != "." {
			made = append(made, rel)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(made, ","), "state dir,state dir/logs,tmp,tmp/s,tmp/s/run"; got != want {
		t.Errorf("created %q, want %q", got, want)
	}
}
