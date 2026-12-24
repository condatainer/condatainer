package project

import (
	"errors"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/utils"
)

// FindFile is where an overlay file a run names is: an absolute path is itself, and a relative one is looked for beside the script that writes it, then in cwd.
//   - scriptDir is empty for a typed value, which no script writes. cwd is empty for the process's own working directory.
//   - found is false when no folder holds the file, and path is then the first folder's.
func FindFile(value, scriptDir, cwd string) (path string, found bool) {
	candidates := fileCandidates(value, scriptDir, cwd)
	for _, candidate := range candidates {
		if utils.FileExists(candidate) {
			return candidate, true
		}
	}
	return candidates[0], false
}

// CheckFile returns nil when FindFile finds the file, else why it does not.
//   - A candidate that is there but cannot be used is the reason, before one that is not found.
func CheckFile(value, scriptDir, cwd string) error {
	problem := utils.ErrFileNotFound
	for _, candidate := range fileCandidates(value, scriptDir, cwd) {
		err := utils.CheckFile(candidate)
		if err == nil {
			return nil
		}
		if errors.Is(problem, utils.ErrFileNotFound) {
			problem = err
		}
	}
	return problem
}

// fileCandidates are the absolute paths a file value may mean, in the order they are tried.
func fileCandidates(value, scriptDir, cwd string) []string {
	value = filepath.FromSlash(value)
	if filepath.IsAbs(value) {
		return []string{filepath.Clean(value)}
	}
	if cwd == "" {
		cwd = "."
	}
	dirs := []string{cwd}
	if scriptDir != "" {
		dirs = []string{scriptDir, cwd}
	}
	out := make([]string, len(dirs))
	for i, dir := range dirs {
		path := filepath.Join(dir, value)
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
		out[i] = path
	}
	return out
}

// Declare turns a value a run mounts into the request it resolves, or returns why it cannot be one.
//   - It is lock.ParseDeclaration, with a file found as FindFile finds it.
//   - In a project a file is keyed by where it is under the root. One outside the project is external, by its absolute path.
//   - A file found in neither folder takes the key either of them is pinned under, else the first folder's.
//   - s is nil outside a project, where a file that is found is made absolute and any other is left as written.
func (s *Standing) Declare(value, scriptDir, cwd string) (lock.Request, string) {
	request, reason := lock.ParseDeclaration(value)
	if reason != "" || request.Kind == lock.KindName {
		return request, reason
	}
	path, found := FindFile(value, scriptDir, cwd)
	if s == nil {
		if found {
			request.Path = path
		}
		return request, ""
	}
	if !found {
		for _, candidate := range fileCandidates(value, scriptDir, cwd) {
			at := fileRequest(s.Root, candidate)
			if _, pinned := s.Lock.Pins[at.Key]; pinned {
				path = candidate
				break
			}
		}
	}
	at := fileRequest(s.Root, path)
	at.Written = value
	return at, ""
}

// fileRequest is the request for the file at an absolute path, as the project at root keys it.
func fileRequest(root, path string) lock.Request {
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	kind := lock.KindPath
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		rel, kind = path, lock.KindExternal
	}
	if utils.IsImg(path) {
		kind = lock.KindWritable
	}
	rel = filepath.ToSlash(rel)
	return lock.Request{Key: lock.PathPrefix + rel, Kind: kind, Path: rel}
}
