package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/jobscript"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
	"github.com/condatainer/condatainer/internal/utils"
)

// isolateHome points HOME at a fresh directory and restores everything the test touches.
func isolateHome(t *testing.T) (realHome string) {
	t.Helper()
	realHome = t.TempDir()
	t.Setenv("HOME", realHome)
	t.Setenv(utils.EnvRealHome, "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	prev, prevJob := Global, jobscript.JobHome
	t.Cleanup(func() { Global, jobscript.JobHome = prev, prevJob })
	return realHome
}

func TestApplyHomeOverride(t *testing.T) {
	realHome := isolateHome(t)
	override := filepath.Join(t.TempDir(), "home")
	settingstest.Override(t, "home_override", override)
	GlobalDataPaths = DataPaths{ImagesDirs: []string{"/stale"}}
	t.Cleanup(func() { GlobalDataPaths = DataPaths{} })

	ApplyHomeOverride()
	ApplyHomeOverride() // a job inheriting both variables applies it again

	if got := os.Getenv("HOME"); got != override {
		t.Errorf("HOME = %q, want %q", got, override)
	}
	if got, _ := utils.RealHome(); got != realHome {
		t.Errorf("RealHome = %q, want %q", got, realHome)
	}
	if len(GlobalDataPaths.ImagesDirs) != 0 {
		t.Errorf("data paths were not reset: %v", GlobalDataPaths.ImagesDirs)
	}
	if jobscript.JobHome != override {
		t.Errorf("JobHome = %q, want %q", jobscript.JobHome, override)
	}
	if want := filepath.Join(override, ".cache", "condatainer"); GetUserCacheDir() != want {
		t.Errorf("cache dir = %q, want %q", GetUserCacheDir(), want)
	}
	if want := filepath.Join(realHome, ".config", "condatainer"); GetUserConfigDir() != want {
		t.Errorf("config dir = %q, want %q", GetUserConfigDir(), want)
	}
}

func TestApplyHomeOverrideUnsetVariable(t *testing.T) {
	realHome := isolateHome(t)
	t.Setenv("CNT_TEST_UNSET_SCRATCH", "")
	settingstest.Override(t, "home_override", "$CNT_TEST_UNSET_SCRATCH/home")

	ApplyHomeOverride()

	if got := os.Getenv("HOME"); got != realHome {
		t.Errorf("HOME = %q, want it left as %q", got, realHome)
	}
	if jobscript.JobHome != "" {
		t.Errorf("JobHome = %q, want empty", jobscript.JobHome)
	}
}

// $HOME and ~ in the value are the user's own home, also in a job, where HOME is replaced already.
func TestApplyHomeOverrideUnderTheRealHome(t *testing.T) {
	for _, value := range []string{"$HOME/scratch/home", "~/scratch/home"} {
		realHome := isolateHome(t)
		settingstest.Override(t, "home_override", value)
		want := filepath.Join(realHome, "scratch", "home")
		for range 2 {
			ApplyHomeOverride()
			if got := os.Getenv("HOME"); got != want {
				t.Errorf("%s: HOME = %q, want %q", value, got, want)
			}
		}
	}
}

func TestHomeOverrideRefusesARelativePath(t *testing.T) {
	isolateHome(t)
	t.Setenv("CNT_TEST_RELATIVE", "rel")
	if dir, err := resolveHomeOverride("$CNT_TEST_RELATIVE/home"); err == nil {
		t.Errorf("a variable that holds a relative path resolved to %s", dir)
	}
	for _, value := range []string{"rel/home", "~other/home"} {
		if err := validateHomeOverride(value); err == nil {
			t.Errorf("%s was accepted", value)
		}
	}
}
