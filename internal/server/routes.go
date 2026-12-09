package server

import (
	"net/http"

	"github.com/condatainer/condatainer/web"
)

// noCache makes a browser refetch the dashboard files on every load. They are
// embedded in the binary and carry no version, so a cached copy would outlive
// an upgrade.
func noCache(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		next.ServeHTTP(w, r)
	})
}

func registerRoutes(mux *http.ServeMux, s *srv) {
	// Static assets
	mux.Handle("/static/", noCache(http.StripPrefix("/static/", http.FileServer(http.FS(web.Files)))))

	// Dashboard root
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		data, err := web.Files.ReadFile("index.html")
		if err != nil {
			http.Error(w, "index.html not found", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(data) //nolint:errcheck
	})

	// A click on a helper link
	mux.HandleFunc("/go", s.handleGo)

	// A helper served under /h/{id}/
	mux.HandleFunc("/h/", s.servePathProxy)

	// REST API
	mux.HandleFunc("/api/status", s.handleStatus)
	mux.HandleFunc("/api/env/check", s.handleEnvCheck)
	mux.HandleFunc("/api/project", s.handleProject)
	mux.HandleFunc("/api/project/pins", s.handleProjectPins)
	mux.HandleFunc("/api/events", s.handleEvents)
	mux.HandleFunc("/api/helpers/installed", s.handleHelpersInstalled)
	mux.HandleFunc("/api/helpers/manager", s.handleHelperManager)
	mux.HandleFunc("/api/helpers/add", s.handleHelperAdd)
	mux.HandleFunc("/api/helpers/remove", s.handleHelperRemove)
	mux.HandleFunc("/api/helpers/upgrade", s.handleHelperUpgrade)
	mux.HandleFunc("/api/helpers/bookmarks", s.handleHelperBookmarks)
	mux.HandleFunc("/api/helpers/finished", s.handleHelpersClearFinished)
	mux.HandleFunc("/api/helpers/", s.handleHelpersSub) // /api/helpers/{id}/...
	mux.HandleFunc("/api/helpers", s.handleHelpersList)
	mux.HandleFunc("/api/overlay/create", s.handleOverlayCreate)
	mux.HandleFunc("/api/overlay/edit", s.handleOverlayEdit)
	mux.HandleFunc("/api/env/info", s.handleEnvInfo)
	mux.HandleFunc("/api/tasks/", s.handleTaskSub)
	mux.HandleFunc("/api/overlays", s.handleOverlaysList)
	mux.HandleFunc("/api/avail/inspect", s.handleAvailInspect)
	mux.HandleFunc("/api/avail", s.handleAvail)
	mux.HandleFunc("/api/search", s.handleSearch)
	mux.HandleFunc("/api/create", s.handleCreate)
	mux.HandleFunc("/api/remove", s.handleRemove)
	mux.HandleFunc("/api/fs", s.handleFS)
	mux.HandleFunc("/api/fs/download", s.handleFSDownload)
	mux.HandleFunc("/api/fs/upload/check", s.handleFSUploadCheck)
	mux.HandleFunc("/api/fs/upload", s.handleFSUpload)
	mux.HandleFunc("/api/fs/bookmarks", s.handleFSBookmarks)
	mux.HandleFunc("/api/fs/copy", s.handleFSCopy)
	mux.HandleFunc("/api/gpu-options", s.handleGpuOptions)
	mux.HandleFunc("/api/partitions", s.handlePartitions)

}
