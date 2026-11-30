package server

import (
	"net/http"
	"runtime"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/utils"
)

// handleAvail serves GET /api/avail[?cwd=dir] — lists available build scripts (local and
// remote, local wins on duplicates, mirroring `condatainer avail`). Template
// scripts are returned collapsed as a single entry carrying their placeholder
// metadata; expanded variants are suppressed.
func (s *srv) handleAvail(w http.ResponseWriter, r *http.Request) {
	type availEntry struct {
		Name           string              `json:"name"`
		Alias          string              `json:"alias,omitempty"` // bare name for default-distro scripts (ubuntu24/build-essential → build-essential)
		Description    string              `json:"description,omitempty"`
		Source         string              `json:"source,omitempty"`
		Container      bool                `json:"container,omitempty"`
		IsTemplate     bool                `json:"is_template,omitempty"`
		TargetTemplate string              `json:"target_template,omitempty"`
		PH             map[string][]string `json:"ph,omitempty"`
		PHDefault      map[string]string   `json:"ph_default,omitempty"` // catalog.AxisDefaults; an axis without one must be chosen
		PHNames        []string            `json:"ph_names,omitempty"`
		Installed      bool                `json:"installed,omitempty"`
	}

	installed := map[string]string{}
	if m, err := container.InstalledOverlays(); err == nil {
		installed = m
	}
	have := build.InstalledVersions(nil)

	// Scripts under the default distro can be addressed by their bare name
	// (e.g. ubuntu24/build-essential → build-essential), matching `condatainer avail`.
	// A cwd standing in a project uses that project's selected root instead.
	distro := config.ResolvedDefaultDistro()
	if cwd := r.URL.Query().Get("cwd"); cwd != "" {
		if standing, err := project.StandingAt(cwd); err == nil && standing != nil {
			if selected := standing.SelectedDistro(); selected != "" {
				distro = selected
			}
		}
	}

	entries := []availEntry{}
	cat, err := config.OpenCatalog(r.Context())
	if err != nil {
		http.Error(w, "failed to open recipe sources: "+err.Error(), http.StatusInternalServerError)
		return
	}
	seen := make(map[string]bool)
	for _, src := range cat {
		found, err := src.Entries(r.Context())
		if err != nil {
			continue
		}
		for name, e := range found {
			if seen[name] {
				continue
			}
			seen[name] = true
			_, isInstalled := installed[name]
			alias := ""
			if a := catalog.ShortForm(distro, name); a != name {
				alias = a
			}
			var phNames []string
			if e.IsTemplate {
				phNames = recipe.NewTemplate(e.TargetTemplate).Names()
			}
			entries = append(entries, availEntry{
				Name:           name,
				Alias:          alias,
				Description:    e.Description,
				Source:         src.Name,
				Container:      strings.HasSuffix(e.Path, ".def"),
				IsTemplate:     e.IsTemplate,
				TargetTemplate: e.TargetTemplate,
				PH:             e.PH,
				PHDefault:      catalog.AxisDefaults(e, have),
				PHNames:        phNames,
				Installed:      isInstalled,
			})
		}
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	writeJSON(w, entries)
}

// handleAvailInspect serves GET /api/avail/inspect?name=<name/version> —
// pre-install info for one recipe: interactive prompts, scheduler directives,
// and whether the name would fall back to a conda install.
func (s *srv) handleAvailInspect(w http.ResponseWriter, r *http.Request) {
	name := utils.NormalizeModule(r.URL.Query().Get("name"))
	if name == "" {
		http.Error(w, "name required", http.StatusBadRequest)
		return
	}

	type inspectResp struct {
		Name                string   `json:"name"`
		Found               bool     `json:"found"`
		CondaFallback       bool     `json:"conda_fallback"`
		Prompts             []string `json:"prompts,omitempty"`
		SchedulerDirectives bool     `json:"scheduler_directives,omitempty"`
		Scheduler           string   `json:"scheduler,omitempty"`
		WillSubmit          bool     `json:"will_submit,omitempty"`
	}
	resp := inspectResp{Name: name}

	cat, err := config.OpenCatalog(r.Context())
	if err != nil {
		http.Error(w, "failed to open recipe sources: "+err.Error(), http.StatusInternalServerError)
		return
	}
	_, found, err := cat.Lookup(r.Context(), name)
	if err != nil {
		http.Error(w, "lookup failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	resp.Found = found
	resp.CondaFallback = !found
	if !found {
		writeJSON(w, resp)
		return
	}

	// The recipe arrives expanded, so prompts and directives read straight off it.
	rec, err := cat.Open(r.Context(), name, nil)
	if err != nil {
		http.Error(w, "failed to read recipe: "+err.Error(), http.StatusBadGateway)
		return
	}
	resp.Prompts = rec.Prompts(runtime.GOARCH)
	resp.SchedulerDirectives = len(rec.Directives) > 0
	if sched := scheduler.ActiveScheduler(); sched != nil {
		resp.Scheduler = string(sched.GetType())
	}
	resp.WillSubmit = resp.SchedulerDirectives && resp.Scheduler != "" && scheduler.Enabled()

	writeJSON(w, resp)
}

// handleSearch serves GET /api/search?q=<term> — exact conda package lookup on
// anaconda.org using the configured channels (first channel that has the
// package, matching install behaviour). Only an exact name match is returned;
// for fuzzy discovery, users go to anaconda.org directly.
func (s *srv) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	if q == "" {
		http.Error(w, "q required", http.StatusBadRequest)
		return
	}

	results, _, err := conda.SearchCondaPackages(q, conda.Channels(), false, 0)
	if err != nil {
		http.Error(w, "conda search failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	if results == nil {
		results = []conda.CondaSearchResult{}
	}
	writeJSON(w, map[string]interface{}{
		"results":  results,
		"platform": conda.CurrentCondaPlatform(),
	})
}
