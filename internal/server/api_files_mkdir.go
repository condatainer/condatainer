package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/utils"
)

// handleFSMkdir serves POST /api/fs?path=...: it creates a folder in the directory at path.
//   - Body: {"name": "..."}, a bare file name.
//   - It answers {"path": newPath}. An existing name is a 409.
func (s *srv) handleFSMkdir(w http.ResponseWriter, r *http.Request) {
	dir := r.URL.Query().Get("path")
	if dir == "" {
		http.Error(w, "path is required", http.StatusBadRequest)
		return
	}

	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || name != filepath.Base(name) || name == "." || name == ".." {
		http.Error(w, "name must be a plain file name, not a path", http.StatusBadRequest)
		return
	}

	info, err := os.Stat(dir)
	if err != nil {
		fsErrorResponse(w, dir, err)
		return
	}
	if !info.IsDir() {
		http.Error(w, "path is not a directory", http.StatusBadRequest)
		return
	}

	newPath := filepath.Join(dir, name)
	if _, err := os.Lstat(newPath); err == nil {
		http.Error(w, fmt.Sprintf("%q already exists", name), http.StatusConflict)
		return
	}
	if err := utils.MkdirAllShared(newPath); err != nil {
		fsErrorResponse(w, newPath, err)
		return
	}

	writeJSON(w, map[string]string{"path": newPath})
}
