package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"log/slog"

	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/image/ext3"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/logging/weblog"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/runtime/container"
	cntexec "github.com/condatainer/condatainer/internal/runtime/exec"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

const helperInstalledCacheTTL = 30 * time.Second

// flushWriter wraps an http.ResponseWriter and flushes after every Write call.
type flushWriter struct {
	w     http.ResponseWriter
	flush func()
}

func (fw flushWriter) Write(p []byte) (int, error) {
	n, err := fw.w.Write(p)
	fw.flush()
	return n, err
}

// depLine is one #DEP: line of a helper, in the order written, as its declaration.
type depLine struct {
	Name     string `json:"name"`
	Optional bool   `json:"optional,omitempty"`
}

// paramEntry is one #PARAM: of a helper, as the form shows it.
type paramEntry struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Default     string   `json:"default,omitempty"`
	Optional    bool     `json:"optional,omitempty"`
	Values      []string `json:"values,omitempty"`
}

// packageEntry is one #ENV_PACKAGE: of a helper, as guided creation installs it.
type packageEntry struct {
	Name   string `json:"name"`
	Spec   string `json:"spec"`
	Prompt string `json:"prompt,omitempty"`
	Pin    bool   `json:"pin,omitempty"`
	Min    string `json:"min,omitempty"`
	Max    string `json:"max,omitempty"`
}

type helperInstalledEntry struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	EnvRequired bool           `json:"env_required,omitempty"`
	Packages    []packageEntry `json:"packages,omitempty"`
	DepLines    []depLine      `json:"dep_lines,omitempty"`
	Singleton   bool           `json:"singleton,omitempty"`
	Params      []paramEntry   `json:"params,omitempty"`
	// PathMode is whether the helper can be served under /h/{id}/.
	PathMode bool `json:"path_mode"`
}

// installedEntryOf is a helper's header as the dashboard lists it.
func installedEntryOf(name string, h helperscript.Header) helperInstalledEntry {
	ent := helperInstalledEntry{Name: name, Description: h.Desc, EnvRequired: h.EnvRequired, Singleton: h.Singleton, PathMode: helper.PathURLMode(h.URLMode)}
	for _, p := range h.Params {
		ent.Params = append(ent.Params, paramEntry{Name: p.Name, Description: p.Desc, Default: p.Default, Optional: p.Optional, Values: p.Values})
	}
	for _, p := range h.Packages {
		ent.Packages = append(ent.Packages, packageEntry{Name: p.Name, Spec: p.Spec, Prompt: p.Prompt, Pin: p.Pin, Min: p.Min, Max: p.Max})
	}
	for _, l := range h.Deps {
		ent.DepLines = append(ent.DepLines, depLine{Name: l.String(), Optional: l.Optional})
	}
	return ent
}

var (
	helperInstalledCacheMu      sync.Mutex
	helperInstalledCacheEntries []helperInstalledEntry
	helperInstalledCacheAt      time.Time
)

func cachedInstalledHelpers() []helperInstalledEntry {
	helperInstalledCacheMu.Lock()
	defer helperInstalledCacheMu.Unlock()
	if helperInstalledCacheEntries != nil && time.Since(helperInstalledCacheAt) < helperInstalledCacheTTL {
		return helperInstalledCacheEntries
	}

	seen := make(map[string]bool)
	var scripts []helperInstalledEntry

	for _, dir := range config.GetHelperScriptSearchPaths() {
		dirEntries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range dirEntries {
			name := e.Name()
			if e.IsDir() || strings.HasPrefix(name, ".") || seen[name] {
				continue
			}
			seen[name] = true
			h, _ := helperscript.Read(filepath.Join(dir, name))
			ent := installedEntryOf(name, h)
			scripts = append(scripts, ent)
		}
	}

	helperInstalledCacheEntries = scripts
	helperInstalledCacheAt = time.Now()
	return scripts
}

func invalidateHelperInstalledCache() {
	helperInstalledCacheMu.Lock()
	helperInstalledCacheEntries = nil
	helperInstalledCacheAt = time.Time{}
	helperInstalledCacheMu.Unlock()
}

// handleHelpersInstalled serves GET /api/helpers/installed: the helpers that can be started.
func (s *srv) handleHelpersInstalled(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("refresh") == "1" {
		invalidateHelperInstalledCache()
	}
	scripts := cachedInstalledHelpers()

	writeJSON(w, scripts)
}

// handleHelpersSub routes /api/helpers/{id-or-name}/{action}.
// Some actions key off the helper run ID (logs, joblog, stop) and others off
// the helper script name (start, find-env, missing-params, running, resources).
func (s *srv) handleHelpersSub(w http.ResponseWriter, r *http.Request) {
	sub := strings.TrimPrefix(r.URL.Path, "/api/helpers/")
	parts := strings.SplitN(sub, "/", 2)
	if len(parts) < 2 {
		http.NotFound(w, r)
		return
	}
	id, action := parts[0], parts[1]

	switch action {
	case "logs":
		s.handleHelperLogs(w, r, id)
	case "joblog":
		s.handleHelperJobLog(w, r, id)
	case "stop":
		s.handleHelperStop(w, r, id)
	case "delete":
		s.handleHelperDelete(w, r, id)
	case "start":
		s.handleHelperStart(w, r, id)
	case "find-env":
		s.handleHelperOverlay(w, r, id)
	case "missing-params":
		s.handleHelperMissingParams(w, r, id)
	case "reuse":
		s.handleHelperReuse(w, r, id)
	case "running":
		s.handleHelperRunning(w, r, id)
	case "resources":
		s.handleHelperResources(w, r, id)
	case "slots":
		s.handleHelperSlots(w, r, id)
	case "config":
		s.handleHelperConfig(w, r, id)
	case "package-versions":
		s.handleHelperPackageVersions(w, r, id)
	default:
		http.NotFound(w, r)
	}
}

// envPath is path as a launch at cwd reads it: a relative one is under cwd. An empty path stays empty.
func envPath(path, cwd string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(utils.ResolveWD(cwd), path)
}

// handleEnvInfo serves GET /api/env/info?path=...&cwd=...: the size and explicitly installed conda specs of an existing .img overlay, read from conda-meta/history.
//   - container.PairedSize and container.PairedInfo read a .img with an autoloaded snapshot as the merged pair.
//   - The size is the pair's combined size, and the specs come from both histories read as one log.
//   - A thin .img would otherwise show a nearly empty history for a full environment.
func (s *srv) handleEnvInfo(w http.ResponseWriter, r *http.Request) {
	path := envPath(r.URL.Query().Get("path"), r.URL.Query().Get("cwd"))
	if path == "" {
		http.Error(w, "path required", http.StatusBadRequest)
		return
	}
	type envInfoResp struct {
		SizeMB   int64    `json:"size_mb"`
		Channels []string `json:"channels"`
		Specs    []string `json:"specs"`
		Snapshot string   `json:"snapshot,omitempty"`
	}
	var resp envInfoResp
	sizeBytes, snapshot := container.PairedSize(path)
	resp.SizeMB = sizeBytes / (1024 * 1024)
	resp.Snapshot = snapshot

	if ci := container.PairedInfo(path, "/cnt_env"); ci != nil {
		resp.Channels = ci.Channels
		resp.Specs = ci.Specs
	}
	writeJSON(w, resp)
}

// handleEnvCheck serves GET /api/env/check?path=...&cwd=...
//   - With no path it answers for the overlay found in cwd.
func (s *srv) handleEnvCheck(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	path := envPath(q.Get("path"), q.Get("cwd"))
	if path == "" {
		path = helper.ResolveEnv(q.Get("cwd"))
	}
	st, err := helper.CheckEnv(r.Context(), path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, st)
}

// handleHelperMissingParams serves GET /api/helpers/{name}/missing-params
func (s *srv) handleHelperMissingParams(w http.ResponseWriter, r *http.Request, name string) {
	scriptPath, err := config.FindHelperScript(name)
	if err != nil {
		http.Error(w, helper.NotFound(name).Error(), http.StatusNotFound)
		return
	}
	supplied := make(map[string]string)
	for k, v := range r.URL.Query() {
		if len(v) > 0 {
			supplied[k] = v[0]
		}
	}
	h, err := helperscript.Read(scriptPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	missing := []string{}
	for _, p := range helper.MissingParams(h.Params, supplied) {
		missing = append(missing, p.Name)
	}
	writeJSON(w, missing)
}

// handleHelperRunning serves GET /api/helpers/{name}/running
func (s *srv) handleHelperRunning(w http.ResponseWriter, r *http.Request, name string) {
	running, err := helper.Running(name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	type resp struct {
		Running          []*helper.HelperRun `json:"running"`
		SingletonBlocked bool                `json:"singleton_blocked"`
	}
	out := resp{Running: running}
	if scriptPath, err := config.FindHelperScript(name); err == nil {
		h, _ := helperscript.Read(scriptPath)
		out.SingletonBlocked = helper.SingletonBlocked(h, running)
	}
	writeJSON(w, out)
}

// slotValue is one #SLOT: of a helper, with what can fill it.
type slotValue struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Default     string   `json:"default,omitempty"`
	Optional    bool     `json:"optional,omitempty"`
	Strict      bool     `json:"strict"`
	Env         []string `json:"env,omitempty"`
	Bin         []string `json:"bin,omitempty"`
	Options     []string `json:"options"`
	// NoLine is the distro, for a slot with a line per distro and none for it.
	NoLine string `json:"no_line,omitempty"`
}

// queryDistro is the distro the page names for its folder with distro=, else the configured one.
func queryDistro(r *http.Request) string {
	return cmp.Or(r.URL.Query().Get("distro"), config.ResolvedDefaultDistro())
}

// handleHelperSlots serves GET /api/helpers/{name}/slots?distro=: each slot of the helper with the overlays that can fill it.
//   - Of a slot with a line per distro, the line of distro= is listed.
//   - The options come from the installed overlays that have the variables and commands the slot needs, so a page can offer only what would launch.
func (s *srv) handleHelperSlots(w http.ResponseWriter, r *http.Request, name string) {
	scriptPath, err := config.FindHelperScript(name)
	if err != nil {
		http.Error(w, helper.NotFound(name).Error(), http.StatusNotFound)
		return
	}
	h, _ := helperscript.Read(scriptPath)
	out := []slotValue{}
	if len(h.Slots) > 0 {
		installed, _ := image.ScanOverlays(image.ScanOptions{})
		for _, d := range mount.ForDistro(h.Slots, queryDistro(r)) {
			value := slotValue{
				Name: d.Name, Description: d.Desc, Default: d.Short(d.Default), Optional: d.Optional, Strict: !d.Open,
				Env: d.Env, Bin: d.Bin, Options: mount.Options(d, installed),
			}
			if d.Missing {
				value.NoLine = d.Distro
			}
			out = append(out, value)
		}
	}
	writeJSON(w, out)
}

// handleHelperPackageVersions serves GET /api/helpers/{name}/package-versions?package=NAME: the versions conda offers for one #ENV_PACKAGE: within its range, newest first, for the prompt= menu of guided creation.
func (s *srv) handleHelperPackageVersions(w http.ResponseWriter, r *http.Request, name string) {
	scriptPath, err := config.FindHelperScript(name)
	if err != nil {
		http.Error(w, helper.NotFound(name).Error(), http.StatusNotFound)
		return
	}
	h, _ := helperscript.Read(scriptPath)
	want := r.URL.Query().Get("package")
	for _, p := range h.Packages {
		if p.Name != want {
			continue
		}
		versions, err := helper.PackageVersions(r.Context(), p)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		writeJSON(w, versions)
		return
	}
	http.Error(w, "no #ENV_PACKAGE: "+want+" in "+name, http.StatusNotFound)
}

// slotValues turns the slots map of a start request into SLOT=OVERLAY bindings, leaving out an empty value.
func slotValues(m map[string]string) []string {
	var out []string
	for name, overlay := range m {
		if strings.TrimSpace(overlay) != "" {
			out = append(out, name+"="+strings.TrimSpace(overlay))
		}
	}
	sort.Strings(out)
	return out
}

// handleHelperResources serves GET /api/helpers/{name}/resources?cpu=&mem=&time=
func (s *srv) handleHelperResources(w http.ResponseWriter, r *http.Request, name string) {
	scriptPath, err := config.FindHelperScript(name)
	if err != nil {
		http.Error(w, helper.NotFound(name).Error(), http.StatusNotFound)
		return
	}
	q := r.URL.Query()
	cpus := 0
	if v := q.Get("cpu"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cpus = n
		}
	}
	var overrides *scheduler.ResourceSpec
	memStr := q.Get("mem")
	timeStr := q.Get("time")
	gpuStr := q.Get("gpu")
	if cpus > 0 || memStr != "" || timeStr != "" || gpuStr != "" {
		overrides = &scheduler.ResourceSpec{}
		if cpus > 0 {
			overrides.CpusPerTask = cpus
		}
		if memStr != "" {
			if mb, err := units.ParseSizeInput(memStr); err == nil {
				overrides.MemPerNodeMB = mb
			}
		}
		if timeStr != "" {
			if d, err := units.ParseTimeInput(timeStr); err == nil {
				overrides.Time = d
			}
		}
		if gpuStr != "" {
			if gpu, err := scheduler.ParseGPU(gpuStr); err == nil {
				overrides.Gpu = gpu
			}
		}
	}
	h, _ := helperscript.Read(scriptPath)
	spec := helper.ResolveResources(h, overrides)
	type resp struct {
		CPU          int    `json:"cpu"`
		MemMB        int64  `json:"mem_mb"`
		WalltimeSecs int64  `json:"walltime_secs"`
		GPU          string `json:"gpu,omitempty"`
		Account      string `json:"account,omitempty"`
		Partition    string `json:"partition,omitempty"`
	}
	out := resp{}
	if spec != nil {
		out.CPU = spec.GetNtasks() * spec.CpusPerTask
		out.MemMB = spec.GetMemPerNodeMB()
		out.WalltimeSecs = int64(spec.Time.Seconds())
		out.GPU = helper.FormatGpuSpec(spec)
	}
	// No script-header tier for account/partition (unlike cpu/mem/time/gpu) —
	// the placeholder is always the scheduler config default.
	out.Account = scheduler.Account()
	out.Partition = scheduler.Partition()
	writeJSON(w, out)
}

// helperConfigReply is a helper's saved config, with its mem and time also as numbers, which the page formats.
type helperConfigReply struct {
	Values   map[string]string `json:"values"`
	MemMB    int64             `json:"mem_mb,omitempty"`
	TimeSecs int64             `json:"time_secs,omitempty"`
}

func helperConfigReplyOf(cfg map[string]string) helperConfigReply {
	out := helperConfigReply{Values: cfg}
	out.MemMB, _ = units.ParseSizeInput(cfg["mem"])
	if d, err := units.ParseTimeInput(cfg["time"]); err == nil {
		out.TimeSecs = int64(d.Seconds())
	}
	return out
}

// handleHelperConfig serves GET/POST /api/helpers/{name}/config.
//   - GET returns the saved per-helper key=value config, as helperConfigReply.
//   - POST accepts a JSON object of updates; empty string value deletes the key. A mem or time is stored with its unit, and one that does not parse is a 400.
//   - A key that is not a run setting, slot.NAME or param.NAME the helper declares, or a value it does not take, is a 400.
//   - A POST for a helper that is not installed is a 404.
func (s *srv) handleHelperConfig(w http.ResponseWriter, r *http.Request, name string) {
	switch r.Method {
	case http.MethodGet:
		cfg, _ := helper.LoadHelperConfig(name)
		if cfg == nil {
			cfg = map[string]string{}
		}
		writeJSON(w, helperConfigReplyOf(cfg))
	case http.MethodPost:
		scriptPath, err := config.FindHelperScript(name)
		if err != nil {
			http.Error(w, helper.NotFound(name).Error(), http.StatusNotFound)
			return
		}
		var updates map[string]string
		if err := json.NewDecoder(r.Body).Decode(&updates); err != nil {
			http.Error(w, "bad request body", http.StatusBadRequest)
			return
		}
		h, _ := helperscript.Read(scriptPath)
		h.Slots = mount.ForDistro(h.Slots, queryDistro(r))
		var refused error
		cfg, err := helper.UpdateHelperConfig(name, func(cfg map[string]string) error {
			refused = applyHelperConfig(h, cfg, updates)
			return refused
		})
		if refused != nil {
			http.Error(w, refused.Error(), http.StatusBadRequest)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, helperConfigReplyOf(cfg))
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// applyHelperConfig puts updates into the saved config of h. An empty value deletes its key.
//   - A value saved before is kept unchecked, so one for another distro does not stop the other settings being saved.
func applyHelperConfig(h helperscript.Header, cfg, updates map[string]string) error {
	for key, value := range updates {
		if value == "" {
			delete(cfg, key)
			continue
		}
		if cfg[key] == value {
			continue
		}
		if err := helper.CheckConfigKey(h, key, value); err != nil {
			return err
		}
		stored, err := helper.NormalizeConfigValue(key, value)
		if err != nil {
			return err
		}
		cfg[key] = stored
	}
	return nil
}

// handleHelperReuse serves GET /api/helpers/{name}/reuse?cwd=... with the
// project's reusable combinations for this helper at cwd's location, newest first.
// It is empty outside a project or when nothing was recorded there.
func (s *srv) handleHelperReuse(w http.ResponseWriter, r *http.Request, name string) {
	cwd := r.URL.Query().Get("cwd")
	empty := []helper.ReuseOption{}
	if cwd == "" {
		writeJSON(w, empty)
		return
	}
	standing, err := project.StandingAt(cwd)
	if err != nil || standing == nil {
		writeJSON(w, empty)
		return
	}
	location, err := filepath.Rel(standing.Root, cwd)
	if err != nil {
		writeJSON(w, empty)
		return
	}
	scriptPath, err := config.FindHelperScript(name)
	if err != nil {
		writeJSON(w, empty)
		return
	}
	h, _ := helperscript.Read(scriptPath)
	used, err := helper.ListReusable(standing.Root, name, filepath.ToSlash(location), h.Slots, standing.DefaultDistro())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if used == nil {
		used = empty
	}
	writeJSON(w, used)
}

// handleHelperOverlay serves GET /api/helpers/{name}/find-env
// cwd is required; if empty, returns no path rather than falling back to the
// server's working directory, which is unrelated to the user's job directory.
func (s *srv) handleHelperOverlay(w http.ResponseWriter, r *http.Request, name string) {
	cwd := r.URL.Query().Get("cwd")
	var path string
	if cwd != "" {
		var err error
		if path, err = helper.FolderEnv(r.Context(), "", cwd, r.URL.Query().Get("no_project") != ""); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"path": path}) //nolint:errcheck
}

// envChangeReq is what a start asks the job to do to its environment overlay.
type envChangeReq struct {
	Create   bool   `json:"create"`
	Size     string `json:"size"`     // to create with, or to resize to; "" keeps the size
	Packages string `json:"packages"` // space-separated
}

func (r envChangeReq) change() (*helper.EnvChange, error) {
	c := &helper.EnvChange{Create: r.Create, Packages: strings.Fields(r.Packages)}
	size := r.Size
	if size == "" && r.Create {
		size = ext3.DefaultSize
	}
	if size != "" {
		mb, err := units.ParseSizeInput(size)
		if err != nil {
			return nil, err
		}
		c.SizeMB = int(mb)
	}
	return c, nil
}

// handleHelperStart serves POST /api/helpers/{name}/start — launches a new helper job.
func (s *srv) handleHelperStart(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}

	type startReq struct {
		CPU       string            `json:"cpu"`
		Mem       string            `json:"mem"`
		Time      string            `json:"time"`
		GPU       string            `json:"gpu"`
		Account   string            `json:"account"`
		Partition string            `json:"partition"`
		CWD       string            `json:"cwd"`
		Overlay   string            `json:"overlay"`
		EnvChange *envChangeReq     `json:"env_change"`
		Overlays  []string          `json:"overlays"`
		Params    map[string]string `json:"params"`
		Slots     map[string]string `json:"slots"`
		NoProject bool              `json:"no_project"`
		NoSubmit  bool              `json:"no_submit"`
		// InstallOptional are the missing optional overlays to install first.
		InstallOptional []string `json:"install_optional"`
	}
	var req startReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request body", http.StatusBadRequest)
		return
	}

	scriptPath, err := config.FindHelperScript(name)
	if err != nil {
		http.Error(w, helper.NotFound(name).Error(), http.StatusNotFound)
		return
	}

	for _, v := range []struct{ key, value string }{{"cpu", req.CPU}, {"mem", req.Mem}, {"time", req.Time}, {"gpu", req.GPU}} {
		if v.value == "" {
			continue
		}
		if _, err := helper.NormalizeConfigValue(v.key, v.value); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	var startOverrides *scheduler.ResourceSpec
	if req.CPU != "" || req.Mem != "" || req.Time != "" || req.GPU != "" {
		startOverrides = &scheduler.ResourceSpec{}
		startOverrides.CpusPerTask, _ = strconv.Atoi(req.CPU)
		startOverrides.MemPerNodeMB, _ = units.ParseSizeInput(req.Mem)
		startOverrides.Time, _ = units.ParseTimeInput(req.Time)
		if req.GPU != "" {
			startOverrides.Gpu, _ = scheduler.ParseGPU(req.GPU)
		}
	}

	opts := helper.RunOptions{
		ScriptPath: scriptPath,
		ScriptName: name,
		Resources:  startOverrides,
		Account:    req.Account,
		Partition:  req.Partition,
		CWD:        req.CWD,
		Overlays:   req.Overlays,
		Slots:      slotValues(req.Slots),
		Params:     req.Params,
		NoProject:  req.NoProject,
		NoSubmit:   req.NoSubmit,

		InstallOptional: req.InstallOptional,
	}
	if saved, err := helper.LoadHelperConfig(name); err == nil && len(saved) > 0 {
		h, _ := helperscript.Read(scriptPath)
		helper.ApplySavedDefaults(h, saved, &opts)
	}
	if req.Overlay != "" {
		opts.EnvImg = req.Overlay
	}
	if req.EnvChange != nil {
		if req.Overlay == "" {
			http.Error(w, "env_change needs an overlay", http.StatusBadRequest)
			return
		}
		if opts.EnvChange, err = req.EnvChange.change(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	flusher, _ := w.(http.Flusher)
	flush := func() {
		if flusher != nil {
			flusher.Flush()
		}
	}
	fmt.Fprintf(w, "Preparing %s...\n", name)
	flush()

	// flushW flushes after every write so log lines reach the browser immediately.
	flushW := flushWriter{w: w, flush: flush}
	planCtx := logging.WithLogger(s.ctx, slog.New(weblog.New(flushW)))
	planCtx = logging.WithWriter(planCtx, flushW)

	plan, err := helper.PlanRun(planCtx, opts)
	if err != nil {
		flush()
		fmt.Fprintf(w, "ERROR: %s\n", planErrMsg(name, err))
		flush()
		return
	}

	id, err := helper.ExecutePlan(s.ctx, plan)
	if err != nil {
		fmt.Fprintf(w, "ERROR: %v\n", err)
		flush()
		return
	}
	notifyJobsChanged()
	fmt.Fprintf(w, "Submitted: %s\n", id)
}

// handleOverlayCreate serves POST /api/overlay/create.
//   - It validates the request synchronously, then starts a background task and immediately returns {"id": "<taskID>"}.
//   - The caller should open GET /api/tasks/<id>/stream to receive SSE progress events.
func (s *srv) handleOverlayCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}

	type createReq struct {
		Name          string `json:"name"`
		Size          string `json:"size"`
		BasePackages  string `json:"base_packages"`
		ExtraPackages string `json:"extra_packages"`
		Helper        string `json:"helper"`
		CWD           string `json:"cwd"`
	}
	var req createReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request body", http.StatusBadRequest)
		return
	}
	if req.Name == "" {
		http.Error(w, "name required", http.StatusBadRequest)
		return
	}

	imgPath := req.Name
	if !filepath.IsAbs(imgPath) {
		cwd := req.CWD
		if cwd == "" {
			cwd, _ = os.Getwd()
		}
		imgPath = filepath.Join(cwd, imgPath)
	}

	// Abort early if the target file already exists to prevent accidental overwrites.
	if _, err := os.Stat(imgPath); err == nil {
		http.Error(w, imgPath+" already exists; delete or rename it first", http.StatusConflict)
		return
	}

	sizeStr := req.Size
	if sizeStr == "" {
		sizeStr = ext3.DefaultSize
	}
	sizeMB64, err := units.ParseSizeInput(sizeStr)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	sizeMB := int(sizeMB64)

	allPkgs := strings.Fields(req.BasePackages)
	if req.ExtraPackages != "" {
		allPkgs = append(allPkgs, strings.Fields(req.ExtraPackages)...)
	}
	// A helper's pin=true packages are pinned once they are installed.
	postInstall := ""
	if req.Helper != "" {
		if scriptPath, err := config.FindHelperScript(req.Helper); err == nil {
			h, _ := helperscript.Read(scriptPath)
			postInstall = helper.PinCommand(h.Packages)
		}
	}

	// Create the background task and return its ID immediately.
	taskID := fmt.Sprintf("overlay-%d", time.Now().UnixNano())
	broker := newSSEBroker()
	ctx, cancel := context.WithCancel(s.ctx)
	s.tasks.Store(taskID, &taskEntry{broker: broker, cancel: cancel})
	writeJSON(w, map[string]string{"id": taskID})

	bw := &brokerWriter{broker}
	ctx = logging.WithLogger(ctx, slog.New(weblog.New(bw)))
	ctx = logging.WithWriter(ctx, bw)
	go func() {
		defer cancel()
		defer s.scheduleTaskCleanup(taskID)

		fmt.Fprintf(bw, "Creating overlay at %s (%s)...\n", imgPath, sizeStr)
		if err := utils.MkdirAllShared(filepath.Dir(imgPath)); err != nil {
			broadcastDone(broker, err)
			return
		}
		opts := &ext3.CreateOptions{
			Path:    imgPath,
			SizeMB:  sizeMB,
			Profile: ext3.ProfileSmall,
		}
		io := cntexec.IO{Stdout: bw, Stderr: bw}
		if len(allPkgs) > 0 {
			fmt.Fprintf(bw, "Installing packages: %s\n", cntexec.DescribeInitialCondaPackages(allPkgs))
		} else {
			fmt.Fprintln(bw, "Skipping conda initialization; no packages were requested")
		}
		if len(allPkgs) > 0 || postInstall != "" {
			if _, err := build.ResolveBase(ctx); err != nil {
				broadcastResult(broker, ctx, fmt.Errorf("create overlay: %w", err))
				return
			}
		}
		if err := cntexec.CreateCondaOverlay(ctx, opts, allPkgs, postInstall, false, io); err != nil {
			broadcastResult(broker, ctx, fmt.Errorf("create overlay: %w", err))
			return
		}

		container.InvalidateInstalledOverlaysCache()
		fmt.Fprintf(bw, "Done. Overlay ready at: %s\n", imgPath)
		// Signal completion with the result path so the client can populate cfg-image.
		result, _ := json.Marshal(map[string]interface{}{"t": "done", "ok": true, "path": imgPath})
		broker.publishFinal(result)
	}()
}

// planErrMsg converts a PlanRun error into a human-readable string for the
// streaming start terminal (used when headers are already committed).
func planErrMsg(name string, err error) string {
	var values *helper.ErrMissingValues
	if errors.As(err, &values) {
		return values.Error()
	}
	var singleton *helper.ErrSingletonRunning
	if errors.As(err, &singleton) {
		return name + " is already running; open it or stop it first"
	}
	var inUse *helper.ErrEnvInUse
	if errors.As(err, &inUse) {
		msg := "environment overlay " + filepath.Base(inUse.Path) + " is in use"
		if inUse.Helper != nil {
			msg += " by helper " + inUse.Helper.ID
		}
		return msg
	}
	return err.Error()
}
