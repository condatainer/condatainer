package lock

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/condatainer/condatainer/internal/notation"
)

// IgnoreFileName is the lock ignore list inside the lock directory.
const IgnoreFileName = "ignore"

// ErrIgnoreNegation reports a `!` line in the lock ignore list.
var ErrIgnoreNegation = errors.New("a `!` line is not allowed in the lock ignore list")

// IgnorePath is the lock ignore list of a project.
func IgnorePath(root string) string { return filepath.Join(Dir(root), IgnoreFileName) }

// members decides which files of a project are scripts the lock reads.
//   - A dot-directory, a lock directory and a directory named in the extra list are skipped.
//   - A path is skipped when the `.gitignore` of its directory or of a parent ignores it. A deeper file wins over a shallower one.
//   - The lock ignore list is applied last. It has no `!` lines.
type members struct {
	root  string
	skip  map[string]bool
	git   map[string]*gitIgnore
	extra *gitIgnore
	// unread is told of a `.gitignore` that cannot be read, which then has no rules. Without it that is an error.
	unread func(error)
}

func newMembers(root string, excludeDirs []string) (*members, error) {
	m := &members{root: root, skip: map[string]bool{DirName: true}, git: map[string]*gitIgnore{}}
	for _, dir := range excludeDirs {
		if dir = strings.TrimSpace(dir); dir != "" {
			m.skip[dir] = true
		}
	}
	text, err := os.ReadFile(IgnorePath(root))
	switch {
	case errors.Is(err, os.ErrNotExist):
		m.extra = parseIgnore(nil)
	case err != nil:
		return nil, err
	default:
		m.extra = parseIgnore(text)
		if lines := m.extra.Negations(); len(lines) > 0 {
			return nil, fmt.Errorf("%s line %d: %w: a file `.gitignore` ignores is not part of the project, so edit `.gitignore` to bring it back",
				IgnorePath(root), lines[0], ErrIgnoreNegation)
		}
	}
	return m, nil
}

// ignores reports whether a slash-separated path under the root is left out. A directory that is left out hides everything inside it.
func (m *members) ignores(rel string, isDir bool) (bool, error) {
	if isDir && (m.skip[path.Base(rel)] || strings.HasPrefix(path.Base(rel), ".")) {
		return true, nil
	}
	ignored, err := m.gitIgnored(rel, isDir)
	return ignored || m.extra.Match(rel, isDir) == ignoreYes, err
}

// gitIgnored applies the `.gitignore` of the path's directory and of each parent; the deepest file that has a verdict decides.
func (m *members) gitIgnored(rel string, isDir bool) (bool, error) {
	for dir := path.Dir(rel); ; dir = path.Dir(dir) {
		if dir == "." {
			dir = ""
		}
		sub := strings.TrimPrefix(strings.TrimPrefix(rel, dir), "/")
		rules, err := m.gitignore(dir)
		if err != nil {
			return false, err
		}
		if verdict := rules.Match(sub, isDir); verdict != ignoreNone {
			return verdict == ignoreYes, nil
		}
		if dir == "" {
			return false, nil
		}
	}
}

// gitignore returns the rules of one directory's `.gitignore`, read once. A directory with none has no rules.
func (m *members) gitignore(dir string) (*gitIgnore, error) {
	if ig, ok := m.git[dir]; ok {
		return ig, nil
	}
	text, err := os.ReadFile(filepath.Join(m.root, filepath.FromSlash(dir), ".gitignore"))
	if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
		if m.unread == nil {
			return nil, err
		}
		m.unread(err)
	}
	ig := parseIgnore(text)
	m.git[dir] = ig
	return ig, nil
}

// IsMember reports whether a script is part of the project, so its declarations are pinned.
//   - It applies the rules `Scan` walks with, to the script and each directory above it.
//   - The script must be inside root.
//   - unread is told of a `.gitignore` that cannot be read, which then has no rules.
func IsMember(root, script string, unread func(error)) (bool, error) {
	rel, err := scriptRel(root, script)
	if err != nil {
		return false, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return false, err
	}
	m, err := newMembers(root, nil)
	if err != nil {
		return false, err
	}
	m.unread = unread
	return m.member(rel)
}

// member reports whether the file at a slash-separated path is kept, with every directory above it.
func (m *members) member(rel string) (bool, error) {
	parts := strings.Split(rel, "/")
	for i := range parts {
		ignored, err := m.ignores(strings.Join(parts[:i+1], "/"), i < len(parts)-1)
		if ignored || err != nil {
			return false, err
		}
	}
	return true, nil
}

// scriptRel returns the slash-separated path of script under root.
func scriptRel(root, script string) (string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	script, err = filepath.Abs(script)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, script)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is not inside %s", script, root)
	}
	return filepath.ToSlash(rel), nil
}

// noteSymlink records a symlink the walk skipped.
//   - A link to a directory is listed by name.
//   - A link to a script is listed unless its target is a script of the project, which the scan reads under its own name.
func (m *members) noteSymlink(file, rel string, result *ScanResult) error {
	info, err := os.Stat(file)
	if err != nil {
		return nil
	}
	if info.IsDir() {
		result.SymlinkedDirs = append(result.SymlinkedDirs, rel)
		return nil
	}
	if !info.Mode().IsRegular() || notation.CheckShebangFile(file) != nil {
		return nil
	}
	if target, ok := m.relativeTarget(file); ok {
		if member, err := m.member(target); member || err != nil {
			return err
		}
	}
	result.SymlinkedScripts = append(result.SymlinkedScripts, rel)
	return nil
}

// relativeTarget returns the project-relative path a symlink resolves to, when it stays inside the project.
func (m *members) relativeTarget(file string) (string, bool) {
	real, err := filepath.EvalSymlinks(file)
	if err != nil {
		return "", false
	}
	root, err := filepath.EvalSymlinks(m.root)
	if err != nil || !within(root, real) {
		return "", false
	}
	rel, err := filepath.Rel(root, real)
	if err != nil {
		return "", false
	}
	return filepath.ToSlash(rel), true
}
