package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/utils"
)

// resolveUploadTarget validates that relPath is a safe relative path and
// returns the absolute target path joined under destAbs. Rejects empty or
// absolute paths, and any path that escapes destAbs after cleaning (e.g. via
// "..").
func resolveUploadTarget(destAbs, relPath string) (string, error) {
	if relPath == "" {
		return "", fmt.Errorf("empty file name")
	}
	if filepath.IsAbs(relPath) {
		return "", fmt.Errorf("absolute paths are not allowed: %s", relPath)
	}
	cleaned := filepath.Clean(relPath)
	target := filepath.Join(destAbs, cleaned)
	rel, err := filepath.Rel(destAbs, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("invalid path: %s", relPath)
	}
	return target, nil
}

// resolveUploadDest validates the dest query param: it must resolve to an
// existing directory. Returns its absolute path.
func resolveUploadDest(r *http.Request) (string, error) {
	dest := r.URL.Query().Get("dest")
	if dest == "" {
		return "", fmt.Errorf("dest is required")
	}
	abs, err := filepath.Abs(dest)
	if err != nil {
		return "", fmt.Errorf("invalid dest: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("dest does not exist: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("dest is not a directory")
	}
	return abs, nil
}

// handleFSUploadCheck serves POST /api/fs/upload/check?dest=... — given a
// JSON body {"paths": [...]} of relative paths a client intends to upload,
// reports which of them already exist under dest. Also validates every path
// (rejecting traversal attempts) so a subsequent handleFSUpload call only
// needs to re-check, not re-derive, path safety.
func (s *srv) handleFSUploadCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	destAbs, err := resolveUploadDest(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	var req struct {
		Paths []string `json:"paths"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	var conflicts []string
	for _, p := range req.Paths {
		target, err := resolveUploadTarget(destAbs, p)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if _, err := os.Stat(target); err == nil {
			conflicts = append(conflicts, p)
		}
	}

	writeJSON(w, map[string]interface{}{"conflicts": conflicts})
}

// handleFSUpload serves POST /api/fs/upload?dest=...&overwrite=true|false.
//   - The body is multipart/form-data. Each part's form field name carries its relative path, and "/" recreates subdirectories under dest.
//   - The path is in the field name because mime/multipart sanitizes Part.FileName() to its basename, while Part.FormName() keeps "/".
//   - Each part is streamed to disk with io.Copy, with no ParseMultipartForm buffering, so large files are not held in memory.
//   - A part is saved as saveUpload does, so one that fails, such as an aborted upload, leaves the file that was there. Earlier parts are kept.
//   - With overwrite=false, a part whose target exists is skipped and listed in the "skipped" response field.
//   - The dashboard resolves conflicts client-side first, so it always sends overwrite=true.
func (s *srv) handleFSUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	destAbs, err := resolveUploadDest(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	overwrite := r.URL.Query().Get("overwrite") == "true"

	mr, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "expected multipart/form-data body", http.StatusBadRequest)
		return
	}

	var written, skipped []string
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		relPath := part.FormName()
		target, err := resolveUploadTarget(destAbs, relPath)
		if err != nil {
			part.Close()
			http.Error(w, fmt.Sprintf("%s (partial upload: %d files already written)", err.Error(), len(written)), http.StatusBadRequest)
			return
		}

		if !overwrite {
			if _, statErr := os.Stat(target); statErr == nil {
				skipped = append(skipped, relPath)
				io.Copy(io.Discard, part) //nolint:errcheck
				part.Close()
				continue
			}
		}

		if err := utils.MkdirAllShared(filepath.Dir(target)); err != nil {
			part.Close()
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		err = saveUpload(target, part)
		part.Close()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		written = append(written, relPath)
	}

	writeJSON(w, map[string]interface{}{"written": written, "skipped": skipped})
}

// saveUpload writes what r holds to target through a temporary file beside it, so target changes only once all of it is on disk.
//   - A file already there keeps its permissions, and a symlink to it stays a link.
//   - A write-protected file, or anything that is not a regular file, is refused.
func saveUpload(target string, r io.Reader) error {
	if real, err := filepath.EvalSymlinks(target); err == nil {
		target = real
	}
	old, err := os.Stat(target)
	switch {
	case err == nil && !old.Mode().IsRegular():
		return fmt.Errorf("%s is not a regular file", target)
	case err == nil && !utils.CanWriteToFile(target):
		return fmt.Errorf("%s is write-protected", target)
	case err != nil && !os.IsNotExist(err):
		return err
	}

	tmp := filepath.Join(filepath.Dir(target), fmt.Sprintf(".upload-%d", time.Now().UnixNano()))
	out, err := utils.CreateFileNew(tmp)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, r)
	// A network disk may report a full quota only here.
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && old != nil {
		err = os.Chmod(tmp, old.Mode().Perm())
	}
	if err == nil {
		err = os.Rename(tmp, target)
	}
	if err != nil {
		os.Remove(tmp) //nolint:errcheck
	}
	return err
}
