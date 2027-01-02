package container

import (
	"slices"
	"strings"
	"testing"
)

// What a condatainer inside needs is set by the launch itself. A shell's own variables are not.
func TestKeptHostEnv(t *testing.T) {
	environ := []string{
		"SLURM_JOB_ID=12", "PBS_NODEFILE=/n", "LSF_TMPDIR=/l", "NCPU=4", "CNT_JOB_NCPU=4", "OMP_NUM_THREADS=4",
		"TMPDIR=/t", "CNT_ROOT=/r", "CNT_EXTRA_ROOT=/x", "CNT_CONFIG_BIND=/d", "SCRATCH=/s", "XDG_CONFIG_HOME=/c", "USER=me", "EDITOR=vi", "MY_TOKEN=s", "TMP=/a", "TEMP=/b", "APPTAINERENV_TEMP=/c",
	}
	got := KeptHostEnv(environ, []string{"--cleanenv", "--no-env=TMP,OTHER"})
	want := []string{
		"SLURM_JOB_ID=12", "PBS_NODEFILE=/n", "LSF_TMPDIR=/l", "NCPU=4", "CNT_JOB_NCPU=4", "OMP_NUM_THREADS=4",
		"TMPDIR=/t", "CNT_ROOT=/r", "CNT_EXTRA_ROOT=/x", "CNT_CONFIG_BIND=/d", "SCRATCH=/s", "XDG_CONFIG_HOME=/c", "USER=me",
	}
	if !slices.Equal(got, want) {
		t.Errorf("kept %q, want %q", got, want)
	}
}

// Apptainer evaluates a value, so one is escaped to arrive as it is on the host.
func TestKeptHostEnvEscapes(t *testing.T) {
	got := KeptHostEnv([]string{"SLURM_JOB_NAME=a$HOME `id` \\ \"q\""}, nil)
	if want := []string{"SLURM_JOB_NAME=a\\$HOME \\`id\\` \\\\ \"q\""}; !slices.Equal(got, want) {
		t.Errorf("kept %q, want %q", got, want)
	}
}

func TestKeptHostEnvYieldsToASetting(t *testing.T) {
	t.Setenv("SLURM_JOB_ID", "12")
	env, _, _ := buildEnvironment(nil, "", false, SetupConfig{EnvSettings: []string{"SLURM_JOB_ID=mine"}})
	if slices.Index(env, "SLURM_JOB_ID=12") > slices.Index(env, "SLURM_JOB_ID=mine") {
		t.Errorf("the host's value comes after the user's: %q", env)
	}
	env, _, _ = buildEnvironment(nil, "", false, SetupConfig{Isolated: true})
	if slices.ContainsFunc(env, func(v string) bool { return strings.HasPrefix(v, "SLURM_") }) {
		t.Errorf("an isolated launch sets the job's variables: %q", env)
	}
}

func TestCondaDefaultEnvNamesOnlyAMountedEnvironment(t *testing.T) {
	if !slices.Contains(hostEnvUnset, "CONDA_DEFAULT_ENV") {
		t.Error("the host's CONDA_DEFAULT_ENV reaches the container")
	}
	for _, mounted := range []bool{true, false} {
		env, _, _ := buildEnvironment(nil, "", mounted, SetupConfig{})
		if got := slices.Contains(env, "CONDA_DEFAULT_ENV=/cnt_env"); got != mounted {
			t.Errorf("environment mounted %v: CONDA_DEFAULT_ENV set %v", mounted, got)
		}
	}
}

func TestASettingKeepsTheSpacesOfItsValue(t *testing.T) {
	env, _, _ := buildEnvironment(nil, "", false, SetupConfig{EnvSettings: []string{" X= a "}})
	if !slices.Contains(env, "X= a ") {
		t.Errorf("the value lost its spaces: %q", env)
	}
}

// A host's own package folders stay unless an environment is mounted or the launch is isolated. A folder of an outer environment never stays.
func TestHomeFolderEnvUnset(t *testing.T) {
	for _, name := range homeFolderEnv {
		t.Setenv(name, "/scratch/me")
	}
	t.Setenv("GOPATH", "/cnt_pkg/go")
	if got := homeFolderEnvUnset(false, false); !slices.Equal(got, []string{"GOPATH"}) {
		t.Errorf("with no environment = %q, want only GOPATH", got)
	}
	for _, c := range [][2]bool{{true, false}, {false, true}} {
		if got := homeFolderEnvUnset(c[0], c[1]); !slices.Equal(got, homeFolderEnv) {
			t.Errorf("mounted, isolated %v = %q, want all", c, got)
		}
	}
}
