package conda

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/procgroup"
)

// -cNAME and -fFILE, as Micromamba also takes them, count as their long forms.
func TestProjectChannelsReadsAttachedValues(t *testing.T) {
	file := filepath.Join(t.TempDir(), "env.yml")
	if err := os.WriteFile(file, []byte("channels: [nvidia]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ arg, want string }{
		{"-cbioconda", "bioconda,conda-forge"},
		{"-f" + file, "nvidia"},
	} {
		if got := strings.Join(projectChannels([]string{"-y", tc.arg}, []string{"conda-forge"}), ","); got != tc.want {
			t.Errorf("%s: channels = %s, want %s", tc.arg, got, tc.want)
		}
	}
}

func TestInstallCreatesFreshPrefixWithNoRCAndExplicitChannels(t *testing.T) {
	env, argsPath := fakeEnvironment(t)
	if err := env.Install(context.Background(), []string{"-y", "-c", "pytorch", "python"}, IO{}); err != nil {
		t.Fatal(err)
	}
	got := readArgumentLines(t, argsPath)
	want := []string{"--no-rc", "install", "--prefix", env.Root, "-c", "pytorch", "-c", "conda-forge", "-c", "bioconda", "-y", "-c", "pytorch", "python"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("micromamba args = %v, want %v", got, want)
	}
	channels, err := ReadChannels(env.CondarcPath)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"pytorch", "conda-forge", "bioconda"}; !reflect.DeepEqual(channels, want) {
		t.Fatalf("channels = %v, want %v", channels, want)
	}
}

// Micromamba rolls back on an interrupt only, and exits with 0 after it.
func TestAStoppedInstallRollsBackAndFails(t *testing.T) {
	old := procgroup.HasTerminal
	t.Cleanup(func() { procgroup.HasTerminal = old })
	for _, terminal := range []bool{true, false} {
		procgroup.HasTerminal = func() bool { return terminal }
		dir := t.TempDir()
		started, rolledBack := filepath.Join(dir, "started"), filepath.Join(dir, "rolled-back")
		script := fmt.Sprintf("#!/bin/bash\ntrap 'sleep 0.2; ps -o pgid= -p $$ > %s; exit 0' INT\n: > %s\nfor i in {1..200}; do sleep 0.05; done\n", rolledBack, started)
		env := &Environment{Root: dir, Micromamba: filepath.Join(dir, "micromamba"), CondarcPath: filepath.Join(dir, ".condarc")}
		if err := os.WriteFile(env.Micromamba, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			for ctx.Err() == nil {
				if _, err := os.Stat(started); err == nil {
					cancel()
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
		err := env.Install(ctx, []string{"-y", "python"}, IO{})
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Errorf("terminal %v: err = %v, want canceled", terminal, err)
		}
		group, err := os.ReadFile(rolledBack)
		if err != nil {
			t.Errorf("terminal %v: the rollback did not finish", terminal)
		}
		if same := strings.TrimSpace(string(group)) == strconv.Itoa(syscall.Getpgrp()); same != terminal {
			t.Errorf("terminal %v: in this process's group = %v", terminal, same)
		}
		if _, err := os.Stat(env.CondarcPath); !os.IsNotExist(err) {
			t.Errorf("terminal %v: a stopped install saved its channels", terminal)
		}
	}
}

// Micromamba gets the Conda packages of a list, and pip runs after it, once they are there.
func TestInstallRunsPipForAnExplicitSpec(t *testing.T) {
	list := filepath.Join(t.TempDir(), "list.txt")
	text := "@CONDATAINER-EXPLICIT\nhttps://conda.anaconda.org/conda-forge/noarch/pip-26-0.conda#abc\npip cowsay==6.1\npip six @ https://lab.org/six.whl\n"
	if err := os.WriteFile(list, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		installed bool
		args      []string
		want      string
	}{
		{"installed", true, []string{"-y", "-f", list}, "cowsay==6.1\nsix @ https://lab.org/six.whl\n"},
		{"answered no", false, []string{"-f", list}, ""},
		{"joined flag", true, []string{"-y", "--file=" + list}, "cowsay==6.1\nsix @ https://lab.org/six.whl\n"},
		{"dry run", true, []string{"--dry-run", "-f", list}, ""},
	} {
		env, argsPath := fakeEnvironment(t)
		requirements := filepath.Join(t.TempDir(), "requirements")
		condaList := filepath.Join(t.TempDir(), "conda")
		script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsPath + "\nfor last; do :; done\ncase \" $* \" in *' run '*) cp \"$last\" " + requirements + ";; *) cp \"${last#--file=}\" " + condaList + ";; esac\n"
		if err := os.WriteFile(env.Micromamba, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		if tc.installed {
			if err := os.MkdirAll(filepath.Join(env.Root, "conda-meta"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(env.Root, "conda-meta", "pip-26-0.json"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := env.Install(t.Context(), tc.args, IO{}); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(condaList); string(got) != "@EXPLICIT\nhttps://conda.anaconda.org/conda-forge/noarch/pip-26-0.conda#abc\n" {
			t.Errorf("%s: Micromamba got %q", tc.name, got)
		}
		got, _ := os.ReadFile(requirements)
		if string(got) != tc.want {
			t.Errorf("%s: pip got %q, want %q", tc.name, got, tc.want)
		}
		if args := strings.Join(readArgumentLines(t, argsPath), " "); tc.want != "" && !strings.Contains(args, "run -p "+env.Root+" python -m pip install --no-deps") {
			t.Errorf("%s: pip ran as %q", tc.name, args)
		}
	}
}

func TestInstallDryRunSavesNoChannels(t *testing.T) {
	env, _ := fakeEnvironment(t)
	if err := env.Install(context.Background(), []string{"--dry-run", "-c", "pytorch", "python"}, IO{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(env.CondarcPath); !os.IsNotExist(err) {
		t.Errorf("a dry run wrote %s: %v", env.CondarcPath, err)
	}
}

func TestInstallCreatesEmptyPrefixWithoutInjectingPackage(t *testing.T) {
	env, argsPath := fakeEnvironment(t)
	env.DefaultChannels = []string{"internal", "conda-forge"}
	if err := env.Install(context.Background(), nil, IO{}); err != nil {
		t.Fatal(err)
	}
	if got, want := readArgumentLines(t, argsPath), []string{"--no-rc", "install", "--prefix", env.Root, "-c", "internal", "-c", "conda-forge"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("micromamba args = %v, want %v", got, want)
	}
	channels, err := ReadChannels(env.CondarcPath)
	if err != nil {
		t.Fatal(err)
	}
	if want := env.DefaultChannels; !reflect.DeepEqual(channels, want) {
		t.Fatalf("channels = %v, want %v", channels, want)
	}
}

func TestProjectChannelsFromEnvironmentFileWithoutChangingArgs(t *testing.T) {
	env, argsPath := fakeEnvironment(t)
	file := filepath.Join(t.TempDir(), "environment.yml")
	if err := os.WriteFile(file, []byte("channels:\n  - bioconda\n  - conda-forge\ndependencies:\n  - samtools\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"-f", file, "--future-option", "value"}
	if err := env.Install(context.Background(), args, IO{}); err != nil {
		t.Fatal(err)
	}
	wantArgs := []string{"--no-rc", "install", "--prefix", env.Root, "-c", "bioconda", "-c", "conda-forge"}
	wantArgs = append(wantArgs, args...)
	if got := readArgumentLines(t, argsPath); !reflect.DeepEqual(got, wantArgs) {
		t.Fatalf("micromamba args = %v, want %v", got, wantArgs)
	}
	channels, err := ReadChannels(env.CondarcPath)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"bioconda", "conda-forge"}; !reflect.DeepEqual(channels, want) {
		t.Fatalf("channels = %v, want %v", channels, want)
	}
}

func TestFreshInstallPreservesExistingProjectCondarc(t *testing.T) {
	env, argsPath := fakeEnvironment(t)
	projectChannels := []string{"local", "conda-forge"}
	if err := WriteChannels(env.CondarcPath, projectChannels); err != nil {
		t.Fatal(err)
	}
	args := []string{"python", "--future-option", "value"}
	if err := env.Install(context.Background(), args, IO{}); err != nil {
		t.Fatal(err)
	}
	wantArgs := append([]string{"--rc-file", env.CondarcPath, "install", "--prefix", env.Root}, args...)
	if got := readArgumentLines(t, argsPath); !reflect.DeepEqual(got, wantArgs) {
		t.Fatalf("micromamba args = %v, want %v", got, wantArgs)
	}
	channels, err := ReadChannels(env.CondarcPath)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(channels, projectChannels) {
		t.Fatalf("channels = %v, want %v", channels, projectChannels)
	}
}

func TestInstallUsesSavedConfigForInitializedPrefix(t *testing.T) {
	env, argsPath := fakeEnvironment(t)
	meta := filepath.Join(env.Root, "conda-meta")
	if err := os.MkdirAll(meta, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(meta, "history"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteChannels(env.CondarcPath, []string{"conda-forge"}); err != nil {
		t.Fatal(err)
	}
	if err := env.Install(context.Background(), []string{"numpy"}, IO{}); err != nil {
		t.Fatal(err)
	}
	got := readArgumentLines(t, argsPath)
	want := []string{"--rc-file", env.CondarcPath, "install", "--prefix", env.Root, "numpy"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("micromamba args = %v, want %v", got, want)
	}
}

func TestRunForwardsUnknownArgumentsUnchanged(t *testing.T) {
	env, argsPath := fakeEnvironment(t)
	args := []string{"remove", "--future-option", "value", "numpy"}
	if err := env.Run(context.Background(), IO{}, args...); err != nil {
		t.Fatal(err)
	}
	want := append([]string{"--no-rc"}, args...)
	if got := readArgumentLines(t, argsPath); !reflect.DeepEqual(got, want) {
		t.Fatalf("micromamba args = %v, want %v", got, want)
	}
}

// The name: of an environment file would select another environment, unless the prefix is an option.
func TestUpdateNamesThePrefix(t *testing.T) {
	env, argsPath := fakeEnvironment(t)
	if err := env.Run(context.Background(), IO{}, "update", "-f", "environment.yml"); err != nil {
		t.Fatal(err)
	}
	want := []string{"--no-rc", "update", "--prefix", env.Root, "-f", "environment.yml"}
	if got := readArgumentLines(t, argsPath); !reflect.DeepEqual(got, want) {
		t.Fatalf("micromamba args = %v, want %v", got, want)
	}
}

func TestCommandEnvSelectsMountedEnvironmentWithoutArguments(t *testing.T) {
	env, _ := fakeEnvironment(t)
	t.Setenv("CONDA_PREFIX", "/host/env")
	t.Setenv("CONDARC", "/host/.condarc")
	t.Setenv("MAMBARC", "/host/.mambarc")
	t.Setenv("MAMBA_NO_RC", "true")
	t.Setenv("MAMBA_TARGET_PREFIX", "/host/target")
	if err := WriteChannels(env.CondarcPath, []string{"conda-forge"}); err != nil {
		t.Fatal(err)
	}

	values := map[string]string{}
	for _, entry := range env.commandEnv() {
		name, value, found := strings.Cut(entry, "=")
		if found {
			values[name] = value
		}
	}
	for _, name := range []string{"CONDA_PREFIX", "MAMBA_ROOT_PREFIX"} {
		if values[name] != env.Root {
			t.Errorf("%s = %q, want %q", name, values[name], env.Root)
		}
	}
	if _, found := values["MAMBA_TARGET_PREFIX"]; found {
		t.Error("MAMBA_TARGET_PREFIX should be unset")
	}
	for _, name := range []string{"CONDARC", "MAMBARC", "MAMBA_NO_RC"} {
		if _, found := values[name]; found {
			t.Errorf("ambient %s should not be inherited", name)
		}
	}
}

func TestCommandEnvDisablesAmbientRcWhenOverlayHasNone(t *testing.T) {
	env, _ := fakeEnvironment(t)
	t.Setenv("CONDARC", "/host/.condarc")

	values := map[string]string{}
	for _, entry := range env.commandEnv() {
		name, value, found := strings.Cut(entry, "=")
		if found {
			values[name] = value
		}
	}
	if _, found := values["CONDARC"]; found {
		t.Error("ambient CONDARC should not be inherited")
	}
	if _, found := values["MAMBA_NO_RC"]; found {
		t.Error("ambient MAMBA_NO_RC should not be inherited")
	}
}

func fakeEnvironment(t *testing.T) (*Environment, string) {
	t.Helper()
	root := t.TempDir()
	argsPath := filepath.Join(t.TempDir(), "args")
	binary := filepath.Join(t.TempDir(), "micromamba")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$MAMBA_TEST_ARGS\"\n"
	if err := os.WriteFile(binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MAMBA_TEST_ARGS", argsPath)
	return &Environment{
		Root:            root,
		CondarcPath:     filepath.Join(root, ".condarc"),
		PinnedPath:      filepath.Join(root, "conda-meta", "pinned"),
		Micromamba:      binary,
		DefaultChannels: []string{"conda-forge", "bioconda"},
		Writable:        true,
	}, argsPath
}

func readArgumentLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}
