package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"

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
	if !isFileName(name) {
		http.Error(w, badFileName, http.StatusBadRequest)
		return
	}

	info, err := os.Stat(dir)
	if err != nil {
		fsErrorResponse(w, dir, err)
		return
	}
	if !info.IsDir() {
		fsErrorResponse(w, dir, syscall.ENOTDIR)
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
