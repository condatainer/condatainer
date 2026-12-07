package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper"
)

// A helper job saves a parameter of its own helper, which the next run reads back. A key the helper does not declare is refused.
func TestHelperConfigSetSavesForTheRunningHelper(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vscode-tunnel"), []byte("#!/bin/bash\n#PARAM: machine_name optional=true export=MACHINE_NAME desc=x\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := config.GlobalDataPaths.HelperScriptsDirs
	config.GlobalDataPaths.HelperScriptsDirs = []string{dir}
	t.Cleanup(func() { config.GlobalDataPaths.HelperScriptsDirs = old })
	t.Setenv("CNT_HELPER_NAME", "vscode-tunnel")

	if err := runHelperConfigSet(helperConfigSetCmd, []string{"param.machine_name", "alice-hpc"}); err != nil {
		t.Fatal(err)
	}
	if v, ok := helper.GetHelperConfigKey("vscode-tunnel", "param.machine_name"); !ok || v != "alice-hpc" {
		t.Errorf("saved param.machine_name = %q, %v", v, ok)
	}
	for _, key := range []string{"param.MACHINE_NAME", "machine_name", "param.other"} {
		if err := runHelperConfigSet(helperConfigSetCmd, []string{key, "x"}); err == nil {
			t.Errorf("%s was saved", key)
		}
	}

	t.Setenv("CNT_HELPER_NAME", "")
	if err := runHelperConfigSet(helperConfigSetCmd, []string{"cpu", "4"}); err == nil {
		t.Error("saved with no $CNT_HELPER_NAME")
	}
}
