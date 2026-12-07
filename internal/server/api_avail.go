package server

import (
	"errors"
	"net/http"
	"runtime"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/scheduler"
)

// handleAvail serves GET /api/avail[?cwd=dir] — lists available build scripts (local and
// remote, local wins on duplicates, mirroring `condatainer avail`). Template
// scripts are returned collapsed as a single entry carrying their placeholder
// metadata; expanded variants are suppressed. A script for a newer client says what it needs.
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
		Needs          string              `json:"needs,omitempty"` // the release it needs, when this client is too old for it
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
		http.Error(w, "failed to open sources: "+err.Error(), http.StatusInternalServerError)
		return
	}
	for name, l := range cat.List(r.Context()) {
		e := l.Entry
		_, isInstalled := installed[name]
		alias := ""
		if a := module.ShortForm(distro, name); a != name {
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
			Source:         l.Source.Name,
			Container:      strings.HasSuffix(e.Path, ".def"),
			IsTemplate:     e.IsTemplate,
			TargetTemplate: e.TargetTemplate,
			PH:             e.PH,
			PHDefault:      catalog.AxisDefaults(e, have),
			PHNames:        phNames,
			Installed:      isInstalled,
			Needs:          l.Needs,
		})
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	writeJSON(w, entries)
}

// handleAvailInspect serves GET /api/avail/inspect?name=<name/version> —
// pre-install info for one recipe: interactive prompts, whether it asks for a job,
// and whether the name would fall back to a conda install, or why create would refuse it.
func (s *srv) handleAvailInspect(w http.ResponseWriter, r *http.Request) {
	name := module.Normalize(r.URL.Query().Get("name"))
	if name == "" {
		http.Error(w, "name required", http.StatusBadRequest)
		return
	}

	type inspectResp struct {
		Name          string   `json:"name"`
		Found         bool     `json:"found"`
		CondaFallback bool     `json:"conda_fallback"`
		Prompts       []string `json:"prompts,omitempty"`
		AsksForJob    bool     `json:"asks_for_job,omitempty"`
		Scheduler     string   `json:"scheduler,omitempty"`
		WillSubmit    bool     `json:"will_submit,omitempty"`
		Refused       string   `json:"refused,omitempty"`
	}
	resp := inspectResp{Name: name}

	cat, err := config.OpenCatalog(r.Context())
	if err != nil {
		http.Error(w, "failed to open sources: "+err.Error(), http.StatusInternalServerError)
		return
	}
	_, found, err := cat.Lookup(r.Context(), name)
	if errors.Is(err, catalog.ErrSkippedRecipe) {
		resp.Refused = err.Error()
		writeJSON(w, resp)
		return
	}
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
	resp.AsksForJob = rec.Resources.Set() || scheduler.HasNativeDirectives(rec.Text)
	if sched := scheduler.ActiveScheduler(); sched != nil {
		resp.Scheduler = string(sched.GetType())
	}
	resp.WillSubmit = resp.AsksForJob && resp.Scheduler != "" && scheduler.Enabled()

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
