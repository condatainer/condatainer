package container

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/utils"
)

// BoundExecDir and BoundExecPath are where the running executable is bound
// inside a container, so a nested call has a stable path to reach it by.
//
// Not /usr/bin. A bind there puts a mount boundary inside the directory dpkg
// unpacks into most, and dpkg then reads the copied-up /usr as something other
// than a directory and refuses every package — "trying to overwrite '/usr',
// which is also in package login".
//
// Under config.ContainerRoot, which is CondaTainer's own and no package writes there.
const (
	BoundExecDir  = config.ContainerRoot + "/bin"
	BoundExecPath = BoundExecDir + "/condatainer"
)

// BoundLibexecDir is where a container sees the toolchain, bound whole under config.ContainerRoot.
const BoundLibexecDir = config.ContainerRoot + "/libexec"

// EnvBind names the variable that adds binds to every run, "|"-separated, each as host[:container[:ro|rw]].
const EnvBind = "CNT_BIND"

// EnvBinds returns the binds listed in CNT_BIND.
func EnvBinds() []string {
	var out []string
	for _, b := range strings.Split(os.Getenv(EnvBind), "|") {
		if b = strings.TrimSpace(b); b != "" {
			out = append(out, b)
		}
	}
	return out
}

// tmpDirEnvVars are the temp directory environment variables read by name, in
// priority order: CNT_TMPDIR is condatainer's own staging root, the rest are what
// the C++ standard library's temp_directory_path() consults. Each scheduler's
// node-local tmp variable follows them.
var tmpDirEnvVars = []string{"CNT_TMPDIR", "TMPDIR", "TMP", "TEMP", "TEMPDIR"}

// tmpDirVars returns every variable that names a temp directory: tmpDirEnvVars, then each scheduler's, whether or not its binary is on PATH.
func tmpDirVars() []string {
	names := slices.Clone(tmpDirEnvVars)
	for _, s := range jobenv.Schedulers {
		names = append(names, s.TmpDir)
	}
	return names
}

// TmpDirBinds returns every host temp directory that exists, so a tool inside the
// container can follow whichever variable it reads. Apptainer binds only /tmp by
// default, and an unbound variable names a host path that is not there — which is
// what micromamba dies on when the site profile exports one of these.
func TmpDirBinds() []string {
	var binds []string
	for _, name := range tmpDirVars() {
		binds = append(binds, NamedDirBinds(os.Getenv(name))...)
	}
	return binds
}

// NamedDirBinds binds a directory that a command or a variable names by path, or nothing when it is not there.
//   - One reached through a symlink is bound at its real path and at the named one, which the container still sees written.
//   - The root directory is not bound, since it would hide the container's own files.
func NamedDirBinds(dir string) []string {
	if dir == "" || !utils.DirExists(dir) {
		return nil
	}
	named, real := filepath.Clean(dir), followed(dir)
	if real == "/" {
		return nil
	}
	if !filepath.IsAbs(named) || named == real {
		return []string{dir}
	}
	return []string{real, real + ":" + named}
}

// ErrDirPath marks a directory that cannot be bound: Apptainer splits a --bind value at commas and colons.
var ErrDirPath = errors.New("a folder with a comma or a colon in its path cannot be mounted")

// CheckDirs refuses a path Apptainer splits among dirs and the current directory, which a launch binds.
//   - binds are the launch's other binds. A directory with a comma passes when one of them, or an automatic one, mounts it already.
func CheckDirs(binds []string, dirs ...string) error {
	if cwd, err := os.Getwd(); err == nil {
		dirs = append(slices.Clip(dirs), cwd)
	}
	all := BindPaths()
	for _, dir := range dirs {
		all = append(all, NamedDirBinds(dir)...)
	}
	all = DeduplicateBindPaths(append(all, binds...))
	for _, dir := range dirs {
		if strings.Contains(dir, ":") || strings.Contains(followed(dir), ":") {
			return fmt.Errorf("%s: %w", dir, ErrDirPath)
		}
		for _, bind := range NamedDirBinds(dir) {
			if strings.Contains(bind, ",") && slices.Contains(all, bind) {
				return fmt.Errorf("%s: %w", dir, ErrDirPath)
			}
		}
	}
	return nil
}

// DeduplicateBindPaths resolves host paths, collapses repeats and drops child paths a parent already covers.
//   - Formats: "/path", "/path:/container", "/path:/container:opts".
//   - A host path is followed through symlinks. A written container path is kept as written.
//   - A container path is bound once, compared cleaned. When one repeats, the later bind wins, whatever its host, so an explicit remap or ro replaces an automatic bind.
//   - A child is dropped when a parent with no options already shows it at the same container path.
func DeduplicateBindPaths(paths []string) []string {
	type bind struct{ host, dest, opts string }
	var binds []bind
	index := map[string]int{}
	for _, raw := range paths {
		if raw == "" {
			continue
		}
		parts := strings.SplitN(raw, ":", 3)
		host := followed(parts[0])
		b := bind{host: host, dest: host}
		if len(parts) >= 2 && parts[1] != "" {
			b.dest = parts[1]
		}
		if len(parts) == 3 {
			b.opts = parts[2]
		}
		key := filepath.Clean(b.dest)
		if i, ok := index[key]; ok {
			binds[i] = b
			continue
		}
		index[key] = len(binds)
		binds = append(binds, b)
	}

	plain := func(b bind) bool { return b.dest == b.host && b.opts == "" }
	covers := func(p, b bind) bool {
		if p == b || p.opts != "" {
			return false
		}
		host, errHost := filepath.Rel(p.host, b.host)
		dest, errDest := filepath.Rel(p.dest, b.dest)
		return errHost == nil && errDest == nil && host == dest && !strings.HasPrefix(host, "..")
	}
	out := make([]string, 0, len(binds))
	for _, b := range binds {
		if b.opts == "" && slices.ContainsFunc(binds, func(p bind) bool { return covers(p, b) }) {
			continue
		}
		if plain(b) {
			out = append(out, b.host)
			continue
		}
		spec := b.host + ":" + b.dest
		if b.opts != "" {
			spec += ":" + b.opts
		}
		out = append(out, spec)
	}
	return out
}

// ContainerPath is where a bind of host appears in the container, cleaned: dest, or the path host leads to when no dest is written.
func ContainerPath(host, dest string) string {
	if dest == "" {
		dest = followed(host)
	}
	return filepath.Clean(dest)
}

// followed is host as an absolute path with its symlinks followed, as far as each can be told.
func followed(host string) string {
	if abs, err := filepath.Abs(host); err == nil {
		host = abs
	}
	if real, err := filepath.EvalSymlinks(host); err == nil {
		return real
	}
	return host
}

// BindPaths collects the automatic binds.
// Deduplication and child path filtering is handled by DeduplicateBindPaths().
func BindPaths() []string {
	var bindPaths []string

	// Add current working directory
	if cwd, err := os.Getwd(); err == nil {
		bindPaths = append(bindPaths, NamedDirBinds(cwd)...)
	}

	bindPaths = append(bindPaths, NamedDirBinds(os.Getenv("SCRATCH"))...)

	// Add every temp directory the host advertises.
	bindPaths = append(bindPaths, TmpDirBinds()...)

	// Collect all base directories
	baseDirs := []string{}

	// Extra root dir (CNT_EXTRA_ROOT, group/lab layer)
	if dir := config.GetExtraRootDir(); dir != "" {
		baseDirs = append(baseDirs, dir)
	}

	// Root, Scratch, User directories
	if dir := config.GetRootDir(); dir != "" {
		baseDirs = append(baseDirs, dir)
	}
	if dir := config.GetScratchDataDir(); dir != "" {
		baseDirs = append(baseDirs, dir)
	}
	if dir := config.GetUserDataDir(); dir != "" {
		baseDirs = append(baseDirs, dir)
	}

	// Add base directories
	for _, dir := range baseDirs {
		if dir == "" {
			continue
		}
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		bindPaths = append(bindPaths, dir)
	}

	// Bind condatainer executable for nested calls.
	// Always bind the actual exe regardless of install location.
	if execPath, err := os.Executable(); err == nil && execPath != "" {
		bindPaths = append(bindPaths, execPath+":"+BoundExecPath+":ro")
	}

	bindPaths = append(bindPaths, realHomeBinds()...)

	return bindPaths
}

// realHomeBinds binds the real home read-only at its own path when home_override replaced HOME, so symlinks into it resolve and a nested condatainer finds the user's config through CNT_REAL_HOME.
//   - The config directory is bound alone when it lies outside the real home.
//   - A directory that contains or sits inside the replacement HOME is skipped.
func realHomeBinds() []string {
	if os.Getenv(utils.EnvRealHome) == "" {
		return nil
	}
	replaced := os.Getenv("HOME")
	var dirs []string
	home, err := utils.RealHome()
	if err == nil && utils.DirExists(home) && !pathsOverlap(home, replaced) {
		dirs = append(dirs, home)
	}
	cfg := config.GetUserConfigDir()
	if utils.DirExists(cfg) && !pathsOverlap(cfg, replaced) && !(len(dirs) > 0 && pathsOverlap(home, cfg)) {
		dirs = append(dirs, cfg)
	}
	binds := make([]string, len(dirs))
	for i, d := range dirs {
		binds[i] = d + ":" + d + ":ro"
	}
	return binds
}

// pathsOverlap reports whether a and b are the same path or one is inside the other.
func pathsOverlap(a, b string) bool {
	inside := func(parent, child string) bool {
		rel, err := filepath.Rel(parent, child)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
	}
	return inside(a, b) || inside(b, a)
}

// replacedHomeFlags makes the replaced HOME the container's home.
//   - Apptainer's default home is the passwd home, not $HOME, so the replacement needs --home.
//   - Nothing is added when HOME was not replaced, or when userFlags already set a home.
func replacedHomeFlags(userFlags []string) []string {
	home := os.Getenv("HOME")
	if real, err := utils.RealHome(); os.Getenv(utils.EnvRealHome) == "" || err != nil || home == "" || home == real {
		return nil
	}
	for _, f := range userFlags {
		if f == "-H" || f == "--home" || strings.HasPrefix(f, "-H=") || strings.HasPrefix(f, "--home=") {
			return nil
		}
	}
	return []string{"--home", home}
}
