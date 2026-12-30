package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	artifactcache "github.com/condatainer/condatainer/internal/artifact/cache"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/utils"
)

// handleRemove serves POST /api/remove — deletes an installed .sqf module overlay and its .env sidecar (mirrors `condatainer remove`).
//   - The path must be one of the currently installed overlays.
//   - Returns 403 when the overlay's directory is read-only and 409 when the overlay is in use (lock held).
func (s *srv) handleRemove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	type removeReq struct {
		Path string `json:"path"`
	}
	var req removeReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request body", http.StatusBadRequest)
		return
	}
	if req.Path == "" || !utils.IsSqf(req.Path) {
		http.Error(w, "path of an installed .sqf overlay required", http.StatusBadRequest)
		return
	}

	// Only allow deleting overlays known to the installed-overlay map, not arbitrary files.
	installed, err := container.InstalledOverlays()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	known := false
	for _, p := range installed {
		if p == req.Path {
			known = true
			break
		}
	}
	if !known {
		http.Error(w, "not an installed overlay: "+req.Path, http.StatusBadRequest)
		return
	}

	if !utils.CanWriteToDir(filepath.Dir(req.Path)) {
		http.Error(w, "overlay directory is read-only", http.StatusForbidden)
		return
	}
	if lock, err := image.AcquireLock(req.Path, true); err != nil {
		// Protected is the caller's answer to change, in use is not.
		status := http.StatusConflict
		if errors.Is(err, image.ErrProtected) {
			status = http.StatusForbidden
		}
		http.Error(w, err.Error(), status)
		return
	} else {
		lock.Close()
	}
	if err := os.Remove(req.Path); err != nil {
		http.Error(w, "failed to remove overlay: "+err.Error(), http.StatusInternalServerError)
		return
	}
	envPath := req.Path + ".env"
	if utils.FileExists(envPath) {
		os.Remove(envPath) //nolint:errcheck
	}
	container.InvalidateInstalledOverlaysCache()
	writeJSON(w, map[string]bool{"ok": true})
}

// removeBlocker says why the overlay at path cannot be removed, or "" when it can.
// A removal needs a writable folder and a writable image. An image in use is not checked here.
func removeBlocker(path string) string {
	switch {
	case !utils.CanWriteToDir(filepath.Dir(path)):
		return "The folder is read-only"
	case !utils.CanWriteToFile(path):
		return "The overlay is write-protected"
	}
	return ""
}

// handleOverlaysList serves GET /api/overlays — lists module (.sqf) overlays.
//
// Scans directly rather than through container.InstalledOverlays: that map's
// bare-name aliases exist for name-to-path resolution, and listing through it
// would show every default-distro OS overlay twice, once under each key
// pointing at the same file.
func (s *srv) handleOverlaysList(w http.ResponseWriter, r *http.Request) {
	scan, err := image.ScanOverlays(image.ScanOptions{})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	installed := image.FirstPaths(scan)
	records := artifactcache.Default().NewBatch()
	defer records.Flush()
	// Type is what the payload is, Format is the file's container format. These
	// were one field holding the extension, which conflated the two.
	type overlayEntry struct {
		Name        string `json:"name"`
		Path        string `json:"path"`
		Size        int64  `json:"size"`
		Type        string `json:"type"`
		Format      string `json:"format"`
		Layer       string `json:"layer,omitempty"`
		Protected   string `json:"protected,omitempty"`
		Description string `json:"description,omitempty"`
	}
	var entries []overlayEntry
	for name, path := range installed {
		if !utils.IsSqf(path) {
			continue
		}
		size := int64(0)
		if info, err := os.Stat(path); err == nil {
			size = info.Size()
		}
		// An image with no readable metadata still lists, as an app with no
		// description — it is installed and removable either way.
		entry := overlayEntry{
			Name:   name,
			Path:   path,
			Size:   size,
			Type:   string(artifact.TypeApp),
			Format: strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), "."),
		}
		if layer := config.LayerOfPath(path); layer != config.LayerUnknown {
			entry.Layer = string(layer)
		}
		entry.Protected = removeBlocker(path)
		if rt, err := meta.ReadRuntimeWithCache(path, records); err == nil {
			entry.Type = string(rt.Type)
			entry.Description = rt.Description
		}
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	writeJSON(w, entries)
}
