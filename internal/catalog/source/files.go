package source

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/catalog"
)

// file is one file to read, with the kind of its reader.
type file struct {
	path    string // absolute
	display string // as a finding names it
	name    string // the path a recipe's name comes from, under recipes/ when the file is
	kind    Kind
	counted bool   // name is counted from a folder, not only the file's own base name
	source  string // the folder holding the recipes/ or helpers/ that the typed path names, "" when it names none
}

// collect lists the files the paths name, once each, in path order. No file at all is ErrNoFiles. allowed are the kinds the caller takes, for the refusal that names them.
//   - A source root is a folder that holds recipes/ or helpers/, and both are read.
//   - A path as it is typed that has a recipes folder in it is read as build recipes, and one that ends in helpers/ or sits directly in it as helpers.
//   - Any other path takes kind. The folders above what was typed are never looked at.
func collect(paths []string, kind Kind, allowed []Kind) ([]file, error) {
	seen := map[string]bool{}
	var out []file
	add := func(f file) {
		if !seen[f.path] {
			seen[f.path] = true
			out = append(out, f)
		}
	}
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(abs)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrNoPath, p)
		}
		if err != nil {
			return nil, err
		}
		var found []file
		if info.IsDir() {
			found, err = collectDir(p, abs, kind, allowed)
		} else {
			var f file
			f, err = fileKind(p, abs, kind, allowed)
			found = []file{f}
		}
		if err != nil {
			return nil, err
		}
		for _, f := range found {
			add(f)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w in %s", ErrNoFiles, strings.Join(paths, ", "))
	}
	slices.SortStableFunc(out, func(a, b file) int { return strings.Compare(a.path, b.path) })
	return out, nil
}

func collectDir(typed, dir string, kind Kind, allowed []Kind) ([]file, error) {
	recipes, helpers := filepath.Join(dir, catalog.RecipesDir), filepath.Join(dir, catalog.HelpersDir)
	var out []file
	root := false
	if isDir(recipes) {
		root = true
		more, err := walk(recipes, recipes, KindBuild, true)
		if err != nil {
			return nil, err
		}
		out = append(out, more...)
	}
	if isDir(helpers) {
		root = true
		more, err := walk(helpers, helpers, KindHelper, false)
		if err != nil {
			return nil, err
		}
		out = append(out, more...)
	}
	if root {
		return inSource(out, dir), nil
	}
	if base, k, ok := within(typed, dir, false); ok {
		out, err := walk(dir, base, k, k == KindBuild)
		return inSource(out, filepath.Dir(base)), err
	}
	if kind == "" {
		return nil, fmt.Errorf("%w: %s holds no %s/ or %s/; name a source root or a path in one, or give --kind %s", ErrNoSource, display(dir), catalog.RecipesDir, catalog.HelpersDir, kindNames(allowed))
	}
	return walk(dir, dir, kind, true)
}

// inSource records source as the source folder of each of files.
func inSource(files []file, source string) []file {
	for i := range files {
		files[i].source = source
	}
	return files
}

// within reports the kind of what a typed path names, and the folder a recipe's name is counted from, from the folders the path itself has.
//   - A path that ends in, or for a file sits directly in, a helpers folder is helpers.
//   - A path with a recipes folder in it is build recipes, counted from that folder.
//   - abs is the path made absolute. A path that goes up again after its recipes folder names nothing.
func within(typed, abs string, isFile bool) (base string, kind Kind, ok bool) {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(typed)), "/")
	dirs := parts
	if isFile {
		dirs = parts[:len(parts)-1]
	}
	if n := len(dirs); n > 0 && dirs[n-1] == catalog.HelpersDir {
		if isFile {
			return filepath.Dir(abs), KindHelper, true
		}
		return abs, KindHelper, true
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if dirs[i] != catalog.RecipesDir || slices.Contains(parts[i+1:], "..") {
			continue
		}
		base = abs
		for range len(parts) - 1 - i {
			base = filepath.Dir(base)
		}
		return base, KindBuild, true
	}
	return "", "", false
}

// walk lists the files below dir that a source offers. base is the folder a recipe's name is counted from.
//   - dir itself may be a link. Names that catalog.SkipName drops are left out, a folder with all it holds.
func walk(dir, base string, kind Kind, recursive bool) ([]file, error) {
	var out []file
	err := fs.WalkDir(os.DirFS(dir), ".", func(rel string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case rel == ".":
			return nil
		case entry.IsDir():
			if !recursive || catalog.SkipName(entry.Name()) {
				return fs.SkipDir
			}
			return nil
		case catalog.SkipName(entry.Name()):
			return nil
		}
		p := filepath.Join(dir, filepath.FromSlash(rel))
		name := entry.Name()
		if kind == KindBuild {
			rel, err := filepath.Rel(base, p)
			if err != nil {
				return err
			}
			name = catalog.RecipesDir + "/" + filepath.ToSlash(rel)
		}
		out = append(out, file{path: p, display: display(p), name: name, kind: kind, counted: true})
		return nil
	})
	return out, err
}

// fileKind gives a file named on its own the kind its typed path says, or kind when the path says none.
func fileKind(typed, abs string, kind Kind, allowed []Kind) (file, error) {
	f := file{path: abs, display: display(abs), name: filepath.Base(abs), kind: kind}
	base, k, ok := within(typed, abs, true)
	if ok {
		f.source = filepath.Dir(base)
	}
	if kind == "" {
		if !ok {
			return file{}, fmt.Errorf("%w: the path %s has no %s/ or %s/ in it; give --kind %s", ErrNeedsKind, typed, catalog.RecipesDir, catalog.HelpersDir, kindNames(allowed))
		}
		f.kind = k
		if k == KindBuild {
			rel, err := filepath.Rel(base, abs)
			if err != nil {
				return file{}, err
			}
			f.name, f.counted = catalog.RecipesDir+"/"+filepath.ToSlash(rel), true
		}
	}
	return f, nil
}

// kindNames lists kinds for a refusal: "build or helper", or "build, run or helper".
func kindNames(kinds []Kind) string {
	names := make([]string, len(kinds))
	for i, k := range kinds {
		names[i] = string(k)
	}
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

// display is the path a finding names: relative to the working directory when the file is below it.
func display(path string) string {
	if wd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(wd, path); err == nil && !strings.HasPrefix(rel, "..") {
			return rel
		}
	}
	return path
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
