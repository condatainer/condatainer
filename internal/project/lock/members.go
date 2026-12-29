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

// gitIgnored reports whether the `.gitignore` files ignore the path.
func (m *members) gitIgnored(rel string, isDir bool) (bool, error) {
	file, _, err := m.gitIgnoredBy(rel, isDir)
	return file != "", err
}

// gitIgnoredBy returns the `.gitignore` that ignores the path, relative to the root, and its line, or "" when none does.
//   - It applies the file of the path's directory and of each parent. The deepest one that has a verdict decides.
func (m *members) gitIgnoredBy(rel string, isDir bool) (file, line string, err error) {
	for dir := path.Dir(rel); ; dir = path.Dir(dir) {
		if dir == "." {
			dir = ""
		}
		sub := strings.TrimPrefix(strings.TrimPrefix(rel, dir), "/")
		rules, err := m.gitignore(dir)
		if err != nil {
			return "", "", err
		}
		if matched := rules.matching(sub, isDir); len(matched) > 0 {
			last := matched[len(matched)-1]
			if last.negate {
				return "", "", nil
			}
			return path.Join(dir, ".gitignore"), last.text, nil
		}
		if dir == "" {
			return "", "", nil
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
//   - A script outside root is not, and neither is one reached through a symlink below root, which `Scan` skips.
//   - unread is told of a `.gitignore` that cannot be read, which then has no rules.
func IsMember(root, script string, unread func(error)) (bool, error) {
	rel, ok := ScriptPath(root, script)
	if !ok || linkedBelow(root, rel) {
		return false, nil
	}
	root, err := filepath.Abs(root)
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

// ScriptPath returns the slash-separated path of script under root, or false when it is outside.
//   - The root may be reached another way, through a symlink to it or to a directory above it.
func ScriptPath(root, script string) (string, bool) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", false
	}
	script, err = filepath.Abs(script)
	if err != nil {
		return "", false
	}
	if within(root, script) {
		return mustRel(root, script), true
	}
	rootInfo, err := os.Stat(root)
	if err != nil {
		return "", false
	}
	for dir := filepath.Dir(script); ; dir = filepath.Dir(dir) {
		if info, err := os.Stat(dir); err == nil && os.SameFile(info, rootInfo) {
			return mustRel(dir, script), true
		}
		if dir == filepath.Dir(dir) {
			return "", false
		}
	}
}

// linkedBelow reports whether the path under root is a symlink or passes through one.
func linkedBelow(root, rel string) bool {
	at := root
	for _, part := range strings.Split(rel, "/") {
		at = filepath.Join(at, part)
		if info, err := os.Lstat(at); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return true
		}
	}
	return false
}

// noteSymlink records a symlink the walk skipped, when it leads to a directory or a script.
func (m *members) noteSymlink(file, rel string, result *ScanResult) {
	info, err := os.Stat(file)
	switch {
	case err != nil:
	case info.IsDir():
		result.SymlinkedDirs = append(result.SymlinkedDirs, rel)
	case info.Mode().IsRegular():
		if script, _ := notation.IsScriptFile(file); script {
			result.SymlinkedScripts = append(result.SymlinkedScripts, rel)
		}
	}
}
