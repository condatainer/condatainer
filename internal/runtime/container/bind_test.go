package container

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/utils"
)

// A container path is bound once: a repeat is replaced by the later bind, whatever
// its host, a remap sits beside the plain bind, and only a plain parent covers a
// plain child.
func TestDeduplicateBindPaths(t *testing.T) {
	x, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	y := filepath.Join(x, "y")
	if err := os.Mkdir(y, 0o755); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		in   []string
		want []string
	}{
		{"a later ro replaces the plain bind", []string{x, x + ":" + x + ":ro"}, []string{x + ":" + x + ":ro"}},
		{"a later bind to the same container path replaces it", []string{x + ":/ref:ro", y + ":/ref"}, []string{y + ":/ref"}},
		{"a remap keeps the plain bind", []string{x, x + ":/work"}, []string{x, x + ":/work"}},
		{"a plain parent covers a plain child", []string{x, y}, []string{x}},
		{"a remapped parent covers a child remapped the same way", []string{x + ":/work", y + ":/work/y"}, []string{x + ":/work"}},
		{"a remapped parent does not", []string{x + ":/work", y}, []string{x + ":/work", y}},
		{"a read-only parent does not", []string{x + ":" + x + ":ro", y}, []string{x + ":" + x + ":ro", y}},
	} {
		if got := DeduplicateBindPaths(tc.in); !slices.Equal(got, tc.want) {
			t.Errorf("%s: DeduplicateBindPaths(%v) = %v, want %v", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestRealHomeBinds(t *testing.T) {
	realHome := t.TempDir()
	cfgDir := filepath.Join(realHome, ".config", "condatainer")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", "")

	t.Setenv("HOME", realHome)
	t.Setenv(utils.EnvRealHome, "")
	if got := realHomeBinds(); len(got) != 0 {
		t.Errorf("binds with HOME not replaced: %v", got)
	}

	// The same path in both variables, as when home_override names the real home itself.
	t.Setenv(utils.EnvRealHome, realHome)
	if got := realHomeBinds(); len(got) != 0 {
		t.Errorf("binds with HOME equal to CNT_REAL_HOME: %v", got)
	}

	t.Setenv("HOME", t.TempDir())
	t.Setenv(utils.EnvRealHome, realHome)
	if got, want := realHomeBinds(), []string{realHome + ":" + realHome + ":ro"}; !slices.Equal(got, want) {
		t.Errorf("binds = %v, want %v", got, want)
	}

	// A replacement inside the real home leaves the home unbound; the config stays reachable.
	inside := filepath.Join(realHome, "scratch-home")
	t.Setenv("HOME", inside)
	if got, want := realHomeBinds(), []string{cfgDir + ":" + cfgDir + ":ro"}; !slices.Equal(got, want) {
		t.Errorf("binds with the replacement inside the real home = %v, want %v", got, want)
	}
}

func TestReplacedHomeFlags(t *testing.T) {
	t.Setenv("HOME", "/home/u")
	t.Setenv(utils.EnvRealHome, "")
	if got := replacedHomeFlags(nil); len(got) != 0 {
		t.Errorf("flags with HOME not replaced: %v", got)
	}
	t.Setenv(utils.EnvRealHome, "/home/u")
	if got := replacedHomeFlags(nil); len(got) != 0 {
		t.Errorf("flags with HOME equal to CNT_REAL_HOME: %v", got)
	}
	t.Setenv("HOME", "/scratch/u/home")
	if got, want := replacedHomeFlags(nil), []string{"--home", "/scratch/u/home"}; !slices.Equal(got, want) {
		t.Errorf("flags = %v, want %v", got, want)
	}
	if got := replacedHomeFlags([]string{"--home", "/x"}); len(got) != 0 {
		t.Errorf("flags beside a user --home: %v", got)
	}
}

// CNT_BIND lists binds separated by "|", so a remap with ":" stays one bind.
func TestEnvBinds(t *testing.T) {
	t.Setenv(EnvBind, " /a | /b:/c:ro ||")
	if got, want := EnvBinds(), []string{"/a", "/b:/c:ro"}; !slices.Equal(got, want) {
		t.Errorf("EnvBinds() = %v, want %v", got, want)
	}
	t.Setenv(EnvBind, "")
	if got := EnvBinds(); len(got) != 0 {
		t.Errorf("EnvBinds() = %v, want none", got)
	}
}

// A job's node-local tmp is bound from its scheduler's variable with no scheduler
// detected, and a variable naming a missing directory binds nothing.
func TestTmpDirBindsReadsSchedulerTmpWithoutScheduler(t *testing.T) {
	for _, env := range tmpDirEnvVars {
		t.Setenv(env, "")
	}
	for _, s := range jobenv.Schedulers {
		t.Setenv(s.TmpDir, "")
	}
	local := t.TempDir()
	t.Setenv(jobenv.Slurm.TmpDir, local)
	t.Setenv(jobenv.PBS.TmpDir, filepath.Join(local, "missing"))
	if got, want := TmpDirBinds(), []string{local}; !slices.Equal(got, want) {
		t.Errorf("TmpDirBinds() = %v, want %v", got, want)
	}
}

// A temp directory behind a symlink is also bound at the path its variable holds.
func TestNamedDirBindsKeepTheNamedPath(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real, link := filepath.Join(root, "nvme"), filepath.Join(root, "localscratch")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string][]string{
		real:                       {real},
		link:                       {real, real + ":" + link},
		filepath.Join(root, "not"): nil,
		"":                         nil,
		"/":                        nil,
	} {
		if got := NamedDirBinds(dir); !slices.Equal(got, want) {
			t.Errorf("NamedDirBinds(%q) = %q, want %q", dir, got, want)
		}
	}
}

// A bind of / would hide the container's own files.
func TestTheRootDirectoryIsNotBound(t *testing.T) {
	t.Chdir("/")
	if got := BindPaths(); slices.Contains(got, "/") {
		t.Errorf("binds = %q", got)
	}
}

func TestCheckDirsRefusesAPathApptainerSplits(t *testing.T) {
	root := t.TempDir()
	mk := func(name string) string {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	plain, comma, colon := mk("plain"), mk("a,b"), mk("a:b")
	for _, v := range append(tmpDirVars(), "SCRATCH") {
		t.Setenv(v, "")
	}
	t.Chdir(plain)
	if err := CheckDirs(nil, plain, ""); err != nil {
		t.Errorf("a plain path: %v", err)
	}
	for _, dir := range []string{comma, colon} {
		if err := CheckDirs(nil, dir); !errors.Is(err, ErrDirPath) || !strings.Contains(err.Error(), dir) {
			t.Errorf("%s: err = %v, want it refused", dir, err)
		}
	}
	if err := CheckDirs([]string{root}, comma); err != nil {
		t.Errorf("a comma below a mounted folder: %v", err)
	}
	t.Chdir(comma)
	if err := CheckDirs(nil); !errors.Is(err, ErrDirPath) {
		t.Errorf("the current directory: err = %v, want it refused", err)
	}
}

// The executable is bound under the one hidden directory CondaTainer uses at the root of a container.
func TestBoundExecutableIsUnderTheContainerRoot(t *testing.T) {
	if !strings.HasPrefix(BoundExecPath, config.ContainerRoot+"/") || filepath.Dir(BoundExecPath) != BoundExecDir {
		t.Errorf("executable at %s, directory %s, root %s", BoundExecPath, BoundExecDir, config.ContainerRoot)
	}
}

// A container path is compared cleaned and kept as written, and a link given as both parts stays the container path.
func TestBindContainerPaths(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target, link := filepath.Join(root, "target"), filepath.Join(root, "link")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	got := DeduplicateBindPaths([]string{"/a:/ref", "/b:/ref/", link + ":" + link + ":ro"})
	if want := []string{"/b:/ref/", target + ":" + link + ":ro"}; !slices.Equal(got, want) {
		t.Errorf("binds = %q, want %q", got, want)
	}
	for _, tc := range [][3]string{{link, "", target}, {link, link + "/", link}, {"/h", "/c/../d", "/d"}} {
		if got := ContainerPath(tc[0], tc[1]); got != tc[2] {
			t.Errorf("ContainerPath(%q, %q) = %q, want %q", tc[0], tc[1], got, tc[2])
		}
	}
}
