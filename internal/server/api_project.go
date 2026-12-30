package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact/capsule"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/project/orchestrate"
	"github.com/condatainer/condatainer/internal/utils"
)

// requiredResolution is how one overlay name, required or optional, resolves for a launch.
// Resolved is empty when nothing answers it; Ident is set only when the
// project pins it.
type requiredResolution struct {
	Name     string `json:"name"`
	Resolved string `json:"resolved,omitempty"`
	Ident    string `json:"ident,omitempty"`
	// Restores is true for an optional name the project pins and this machine lacks, which a launch restores.
	Restores bool `json:"restores,omitempty"`
}

type projectInfo struct {
	Root string `json:"root"`
	// HasProject is true when a project stands at the cwd, even when no_project hides it from the rest of the answer.
	HasProject bool                 `json:"has_project"`
	CWD        string               `json:"cwd"`
	Distro     string               `json:"distro"`
	Required   []requiredResolution `json:"required"`
	// Optional resolves the optional names the same way. An empty Resolved means the launch skips it.
	Optional []requiredResolution `json:"optional"`
}

// handleProject serves GET /api/project?cwd=&name=...&optional=...&no_project=1
//   - (root, distro and how each required and optional overlay name resolves) and POST /api/project (create cnt-lock/ at cwd).
//   - Reading resolves only what is already on disk.
//   - no_project answers as a launch with --no-project does: no root, the configured distro, names by installed overlay.
func (s *srv) handleProject(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.handleProjectInfo(w, r)
	case http.MethodPost:
		s.handleProjectCreate(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *srv) handleProjectInfo(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	cwd := q.Get("cwd")
	if cwd == "" {
		writeJSON(w, projectInfo{Required: []requiredResolution{}, Optional: []requiredResolution{}})
		return
	}
	cwd, err := filepath.Abs(cwd)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	standing, err := project.StandingAt(cwd)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	hasProject := standing != nil
	if q.Get("no_project") != "" {
		standing = nil
	}
	info := projectInfo{HasProject: hasProject, CWD: cwd, Distro: config.ResolvedDefaultDistro(), Required: []requiredResolution{}, Optional: []requiredResolution{}}
	if standing != nil {
		info.Root = standing.Root
		if d := standing.SelectedDistro(); d != "" {
			info.Distro = d
		}
	}
	for _, name := range q["name"] {
		info.Required = append(info.Required, resolveRequired(r, standing, cwd, info.Distro, name))
	}
	for _, name := range q["optional"] {
		out := resolveRequired(r, standing, cwd, info.Distro, name)
		if out.Resolved == "" && standing != nil {
			out.Restores = restores(r, standing, cwd, name)
		}
		info.Optional = append(info.Optional, out)
	}
	writeJSON(w, info)
}

// resolveRequired resolves one name the way a launch does: through the
// project's pins when standing in one, by installed name otherwise. A name
// nothing answers comes back with Resolved empty.
func resolveRequired(r *http.Request, standing *project.Standing, cwd, distro, name string) requiredResolution {
	out := requiredResolution{Name: name}
	if standing != nil {
		// As a launch resolves it: a pin if there is one, else what is installed.
		mounts, err := standing.ResolveNames(r.Context(), cwd, []string{name})
		if err != nil || len(mounts) != 1 || mounts[0].Path == "" {
			return out
		}
		out.Resolved = mounts[0].Name
		out.Ident = shortIdentity(mounts[0].Identity)
		return out
	}
	mounts, err := project.ResolveInstalled(r.Context(), []string{name}, distro)
	if err != nil || len(mounts) != 1 || mounts[0].Path == "" {
		return out
	}
	if out.Resolved = mounts[0].Name; out.Resolved == "" {
		out.Resolved = name // a file is named as written
	}
	return out
}

// restores reports that name has a pin absent here that a restore can supply.
func restores(r *http.Request, standing *project.Standing, cwd, name string) bool {
	pins, err := standing.Absent(r.Context(), cwd, []string{name}, "")
	return err == nil && slices.ContainsFunc(pins, func(key string) bool { return key != lock.BaseKey })
}

// handleProjectCreate creates a project at cwd with no scan: cnt-lock/ plus
// the default distro's base pin. A base that cannot be pinned still leaves the
// project created, and comes back as "warning".
func (s *srv) handleProjectCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CWD string `json:"cwd"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.CWD == "" {
		http.Error(w, "cwd is required", http.StatusBadRequest)
		return
	}
	root, err := filepath.Abs(req.CWD)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	out := map[string]string{"root": root}
	if _, err := orchestrate.Init(r.Context(), root); err != nil {
		if _, statErr := os.Stat(lock.Dir(root)); statErr != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		out["warning"] = err.Error()
	}
	writeJSON(w, out)
}

type projectPin struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	Ident string `json:"ident"`
}

// handleProjectPins serves GET /api/project/pins?cwd= — the .sqf overlays
// pinned by the project cwd stands in that are available here, base excluded.
func (s *srv) handleProjectPins(w http.ResponseWriter, r *http.Request) {
	out := []projectPin{}
	cwd := r.URL.Query().Get("cwd")
	if cwd == "" {
		writeJSON(w, out)
		return
	}
	standing, err := project.StandingAt(cwd)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if standing == nil {
		writeJSON(w, out)
		return
	}
	var requests []lock.Request
	for key := range standing.Lock.Pins {
		if key == lock.BaseKey {
			continue
		}
		request, reason := lock.ParseDeclaration(strings.TrimPrefix(key, lock.PathPrefix))
		if reason != "" || request.Key != key {
			continue
		}
		requests = append(requests, request)
	}
	resolution, err := project.Resolve(r.Context(), standing.Root, standing.Lock, requests, project.ResolveOptions{})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	for _, mount := range resolution.Mounts {
		if !utils.IsSqf(mount.Path) {
			continue
		}
		out = append(out, projectPin{Name: mount.Request, Path: mount.Path, Ident: shortIdentity(mount.Identity)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, out)
}

func shortIdentity(digest string) string {
	ident := strings.TrimPrefix(digest, "sha256:")
	return ident[:min(len(ident), capsule.IdentityChars)]
}
