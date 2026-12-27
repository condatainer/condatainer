// Package testenv isolates a test binary from the CondaTainer installation and
// configuration of the machine it runs on.
package testenv

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
)

// libexecToolDirs are the directories under the toolchain that hold executables.
var libexecToolDirs = []string{"bin", filepath.Join("lib", "apptainer", "bin")}

// LibexecOnPath puts the toolchain's tool directories first on PATH, so a test that runs mksquashfs, unsquashfs or fuse-overlayfs gets the provisioned copy before any other.
//   - The toolchain is CNT_LIBEXEC, else <CNT_ROOT>/libexec, as the environment names them when it is called.
//   - A directory that does not exist is skipped, and with none the PATH is unchanged.
//   - Isolate calls it before it clears CNT_*. A test binary that does not isolate calls it from TestMain.
func LibexecOnPath() {
	dir := os.ExpandEnv(os.Getenv("CNT_LIBEXEC"))
	if dir == "" {
		if root := os.Getenv("CNT_ROOT"); root != "" {
			dir = filepath.Join(root, "libexec")
		}
	}
	if dir == "" {
		return
	}
	var tools []string
	for _, sub := range libexecToolDirs {
		if info, err := os.Stat(filepath.Join(dir, sub)); err == nil && info.IsDir() {
			tools = append(tools, filepath.Join(dir, sub))
		}
	}
	if len(tools) == 0 {
		return
	}
	os.Setenv("PATH", strings.Join(append(tools, os.Getenv("PATH")), string(os.PathListSeparator)))
}

// Isolate points HOME and every data root at a fresh temporary directory, clears every CNT_* variable and every job variable (ClearJobEnv), and fixes default_distro, which every command requires.
//   - It puts the toolchain's tools on PATH first (LibexecOnPath), since the isolated root has none.
//   - It returns a func that removes the directory.
//   - Call it from TestMain before any test runs: config caches the installation root on first use, so a later t.Setenv has no effect.
func Isolate() (cleanup func()) {
	LibexecOnPath()
	dir, err := os.MkdirTemp("", "condatainer-test-")
	if err != nil {
		panic(err)
	}
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, cntPrefix) {
			os.Unsetenv(name)
		}
	}
	ClearJobEnv()
	for name, value := range map[string]string{
		"HOME":                      dir,
		"CNT_ROOT":                  dir,
		"CNT_CONFIG_DEFAULT_DISTRO": "ubuntu24",
		"SCRATCH":                   "",
		"XDG_DATA_HOME":             "",
		"XDG_CONFIG_HOME":           "",
	} {
		os.Setenv(name, value)
	}
	return func() { os.RemoveAll(dir) }
}

// cntPrefix starts the copy of each resource variable a CondaTainer job script exports.
const cntPrefix = "CNT_"

// jobEnvNames are the job variables outside the scheduler prefixes: the ones PBS and CUDA set, OMP_NUM_THREADS, which PBS and a run set, each scheduler's tmp directory, and the resource variables CondaTainer exports, plain and with the CNT_ prefix, with CNT_JOB_ID, the job they describe.
func jobEnvNames() []string {
	names := []string{cntPrefix + "JOB_ID", "NCPUS", "CUDA_VISIBLE_DEVICES", "OMP_NUM_THREADS"}
	for _, s := range jobenv.Schedulers {
		names = append(names, s.TmpDir)
	}
	for _, name := range jobenv.Resources {
		names = append(names, name, cntPrefix+name)
	}
	return names
}

// jobEnv lists the names of the job variables in the environment.
func jobEnv() []string {
	others := jobEnvNames()
	var names []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		hit := slices.Contains(others, name)
		for _, s := range jobenv.Schedulers {
			for _, prefix := range s.Prefixes {
				hit = hit || strings.HasPrefix(name, prefix)
			}
		}
		if hit {
			names = append(names, name)
		}
	}
	return names
}

// ClearJobEnv removes every job variable from the process, so the machine a test runs on, whether a login node, a SLURM, PBS, LSF or HTCondor job or a container in one, does not decide its result.
//   - Isolate calls it. A test binary that does not isolate calls it from TestMain.
func ClearJobEnv() {
	for _, name := range jobEnv() {
		os.Unsetenv(name)
	}
}

// ClearJobEnvFor removes every job variable for one test and puts them back when it ends.
func ClearJobEnvFor(t testing.TB) {
	t.Helper()
	for _, name := range jobEnv() {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
}

// Recipe is a recipe body that a build can run: a script gets a line reading $CNT_BUILD_PREFIX, and a definition at a .def path is returned as written.
func Recipe(rel, body string) string {
	if strings.HasSuffix(rel, ".def") {
		return body
	}
	return body + "echo \"$CNT_BUILD_PREFIX\"\n"
}

// Executable writes an executable file of the given name to a folder of its own, and returns its path.
func Executable(t testing.TB, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// SquashFSHeader is a file that passes as an empty SquashFS image where only the header is read.
var SquashFSHeader = "hsqs" + strings.Repeat("\x00", 44)
