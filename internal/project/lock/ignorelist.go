package lock

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
)

// IgnoreLine turns a command-line path into the line the lock ignore list stores.
//   - A relative path is taken from cwd, and a leading `/` is the project root. An absolute path inside the project is converted to its root-relative form.
//   - The line is anchored at the root with a leading `/`, and a trailing `/` is kept.
//   - A path that climbs out of the project, or names the whole project, is an error.
func IgnoreLine(root, cwd, arg string) (string, error) {
	dirOnly := strings.HasSuffix(arg, "/")
	var rel string
	switch {
	case filepath.IsAbs(arg) && !within(root, arg):
		rel = strings.TrimPrefix(path.Clean(filepath.ToSlash(arg)), "/")
		if rel == "" {
			rel = "."
		}
	case filepath.IsAbs(arg):
		rel = mustRel(root, arg)
	default:
		rel = mustRel(root, filepath.Join(cwd, arg))
	}
	if rel == "." {
		return "", fmt.Errorf("%s is the whole project", arg)
	}
	if rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("%s is outside the project", arg)
	}
	line := "/" + rel
	if dirOnly {
		line += "/"
	}
	return line, nil
}

func within(root, file string) bool {
	rel, err := filepath.Rel(root, file)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func mustRel(root, file string) string {
	rel, err := filepath.Rel(root, file)
	if err != nil {
		return ".."
	}
	return filepath.ToSlash(rel)
}

// ReadIgnoreList returns the non-blank lines of the lock ignore list, comments included, in file order. A missing file is an empty list.
func ReadIgnoreList(root string) ([]string, error) {
	text, err := os.ReadFile(IgnorePath(root))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, line := range strings.Split(string(text), "\n") {
		if line = strings.TrimRight(line, "\r"); strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines, nil
}

// WriteIgnoreList stores the lines sorted and without repeats, and removes the file when none are left.
//   - The list is committed with the lock, so the order is fixed to keep a diff to the lines that changed.
//   - The write goes to a sibling file and is renamed into place.
func WriteIgnoreList(root string, lines []string) error {
	lines = append([]string(nil), lines...)
	sort.Strings(lines)
	var out strings.Builder
	for i, line := range lines {
		if i == 0 || line != lines[i-1] {
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}
	if out.Len() == 0 {
		if err := os.Remove(IgnorePath(root)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := utils.MkdirAllShared(Dir(root)); err != nil {
		return err
	}
	staged := filepath.Join(Dir(root), stagingName("ignore"))
	defer os.Remove(staged) //nolint:errcheck
	temp, err := utils.CreateFileWritable(staged)
	if err != nil {
		return err
	}
	if _, err := temp.WriteString(out.String()); err != nil {
		temp.Close() //nolint:errcheck
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(staged, IgnorePath(root)); err != nil {
		return err
	}
	utils.ShareWithParentGroup(IgnorePath(root))
	return nil
}

// IgnoredByGit reports whether the `.gitignore` files already ignore a path of the project, or a directory above it.
func IgnoredByGit(root, rel string) (bool, error) {
	m, err := newMembers(root, nil)
	if err != nil {
		return false, err
	}
	for _, isDir := range []bool{false, true} {
		parts := strings.Split(strings.Trim(rel, "/"), "/")
		for i := range parts {
			ignored, err := m.gitIgnored(strings.Join(parts[:i+1], "/"), isDir || i < len(parts)-1)
			if ignored || err != nil {
				return ignored, err
			}
		}
	}
	return false, nil
}

// ScriptsMatching lists the project's scripts that one ignore line would leave out, whatever the lock ignore list holds now. A file that cannot be read counts as one.
func ScriptsMatching(root, line string) ([]string, error) {
	m, err := newMembers(root, nil)
	if err != nil {
		return nil, err
	}
	m.extra = parseIgnore(nil)
	pattern := parseIgnore([]byte(line))
	var scripts []string
	match := func(rel string) {
		parts := strings.Split(rel, "/")
		for i := range parts {
			if pattern.Match(strings.Join(parts[:i+1], "/"), i < len(parts)-1) == ignoreYes {
				scripts = append(scripts, rel)
				return
			}
		}
	}
	err = walkScripts(root, m, func(_, rel string) error {
		match(rel)
		return nil
	}, nil, func(rel string, _ error) { match(rel) })
	return scripts, err
}

// IgnoreRule is a line of an ignore file and what it leaves out of the lock.
type IgnoreRule struct {
	// Line is the line as it is written.
	Line string
	// Gitignore is the `.gitignore` that holds it, relative to the root, or "" for the lock ignore list.
	Gitignore string
	// Matches counts the folders and scripts it leaves out. A folder counts as one, whatever is in it.
	Matches int
	// Path is the first of them, relative to the root. A folder ends in "/".
	Path string
}

// ListIgnored lists the lines that leave something out of the lock, and every line of the lock ignore list.
//   - They are in the order of the first path each one leaves out. A line that leaves out nothing is last.
//   - An ignored folder is counted once and is not read.
//   - An ignored file counts when it is a script, or a symlink the lock ignore list names.
//   - A dot-directory and the lock directory are always left out, whatever the files say, so they do not count.
//   - unread is told of a `.gitignore` that cannot be read, which then has no rules.
func ListIgnored(root string, unread func(error)) ([]IgnoreRule, error) {
	m, err := newMembers(root, nil)
	if err != nil {
		return nil, err
	}
	m.unread = unread
	var found []*IgnoreRule
	count := func(gitignore, line, rel string, isDir bool) {
		i := slices.IndexFunc(found, func(r *IgnoreRule) bool { return r.Gitignore == gitignore && r.Line == line })
		if i < 0 {
			i = len(found)
			found = append(found, &IgnoreRule{Line: line, Gitignore: gitignore, Path: rel})
			if isDir {
				found[i].Path += "/"
			}
		}
		found[i].Matches++
	}
	err = filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
		if err != nil || file == root {
			return err
		}
		rel, isDir := mustRel(root, file), entry.IsDir()
		if isDir && (m.skip[entry.Name()] || strings.HasPrefix(entry.Name(), ".")) {
			return filepath.SkipDir
		}
		gitignore, line, err := m.gitIgnoredBy(rel, isDir)
		if err != nil {
			return err
		}
		lines := []string{line}
		if gitignore == "" {
			lines = nil
			for _, rule := range m.extra.matching(rel, isDir) {
				lines = append(lines, rule.text)
			}
		}
		if len(lines) == 0 {
			return nil
		}
		link := entry.Type()&fs.ModeSymlink != 0 && gitignore == ""
		if !isDir && !link && (!entry.Type().IsRegular() || !isScript(file)) {
			return nil
		}
		for _, line := range lines {
			count(gitignore, line, rel, isDir)
		}
		if isDir {
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	rules := make([]IgnoreRule, 0, len(found))
	for _, rule := range found {
		rules = append(rules, *rule)
	}
	for _, line := range m.extra.rules {
		if !slices.ContainsFunc(rules, func(r IgnoreRule) bool { return r.Gitignore == "" && r.Line == line.text }) {
			rules = append(rules, IgnoreRule{Line: line.text})
		}
	}
	return rules, nil
}

// isScript reports whether a file is a script. One that cannot be read may be, so it counts.
func isScript(file string) bool {
	script, err := notation.IsScriptFile(file)
	return script || err != nil
}
