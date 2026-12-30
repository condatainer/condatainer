package lock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/condatainer/condatainer/internal/config"
)

// ErrNoProject reports that no cnt-lock/ was found at or above a directory.
var ErrNoProject = errors.New("no project found")

// RootAt returns dir when it directly contains cnt-lock/, and ErrNoProject
// otherwise. Nothing searches a parent: only cnt-lock/ marks a project, never a
// Git root, since a repository may hold several projects or none.
func RootAt(dir string) (string, error) {
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if info, err := os.Stat(filepath.Join(absolute, DirName)); err == nil && info.IsDir() {
		return absolute, nil
	}
	return "", fmt.Errorf("%w at %s", ErrNoProject, absolute)
}

// RootAbove walks up from dir to the nearest directory containing cnt-lock/, or ErrNoProject.
func RootAbove(dir string) (string, error) {
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for {
		if info, err := os.Stat(filepath.Join(absolute, DirName)); err == nil && info.IsDir() {
			return absolute, nil
		}
		parent := filepath.Dir(absolute)
		if parent == absolute {
			return "", fmt.Errorf("%w at or above %s", ErrNoProject, dir)
		}
		absolute = parent
	}
}

// RootFor resolves the project root a command should act on: the explicit
// --project directory when given, otherwise the nearest at or above start.
//   - An explicit directory holds cnt-lock/ itself, and nothing above it is searched.
func RootFor(explicit, start string) (string, error) {
	if explicit == "" {
		return RootAbove(start)
	}
	dir, err := filepath.Abs(explicit)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("project path is not a directory: %s", dir)
	}
	return RootAt(dir)
}

// Dir is the lock directory inside a project root.
func Dir(root string) string { return filepath.Join(root, DirName) }

// FilePath is the lock document inside a project root.
func FilePath(root string) string { return filepath.Join(Dir(root), FileName) }

// ProvenancePath is the vendored artifact directory inside a project root.
func ProvenancePath(root string) string { return filepath.Join(Dir(root), ProvenanceDir) }

// ImagesPath is the images directory inside a project root, for the builds the project keeps itself.
func ImagesPath(root string) string { return filepath.Join(Dir(root), "images") }

// SearchDirs are where a build for the project at root is looked up: the project's own images directory, then the configured roots.
func SearchDirs(root string) []string {
	return slices.Concat([]string{ImagesPath(root)}, config.GetImageSearchPaths())
}

// Load reads and validates a project's lock. A project with a cnt-lock/ but no
// lock.json yet is an empty lock, not an error: `project lock` creates the
// directory before it has anything to record. A command that changes the lock
// reads it with LoadForWrite.
func Load(root string) (*Lock, error) {
	data, err := os.ReadFile(FilePath(root))
	if errors.Is(err, os.ErrNotExist) {
		return New(), nil
	}
	if err != nil {
		return nil, err
	}
	return Unmarshal(data)
}
