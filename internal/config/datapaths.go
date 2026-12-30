package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/condatainer/condatainer/internal/nodeproc"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/choice"
)

// =============================================================================
// Types & Globals
// =============================================================================

// DataPaths holds the search paths for data directories.
// Read order: scratch → user → extra-root → root (first match wins for lookups).
// Write order is the opposite — extra-root → root → scratch → user, first writable —
// so reads resolve nearest and writes land furthest out. See searchPaths.
type DataPaths struct {
	ImagesDirs        []string // Search paths for images
	HelperScriptsDirs []string // Search paths for helper scripts
}

// GlobalDataPaths holds the computed data paths.
var GlobalDataPaths DataPaths

//=============================================================================
// Config Getters (env/layers)
// =============================================================================

// GetExtraRootDir returns the extra root directory from CNT_EXTRA_ROOT env var.
//   - Single value, env only (no config key).
//   - Used for group/lab shared installations.
//   - Returns empty string if not set.
//   - Cached via sync.Once.
func GetExtraRootDir() string {
	extraRootOnce.Do(func() {
		root := os.Getenv("CNT_EXTRA_ROOT")
		if root == "" {
			return
		}
		root = os.ExpandEnv(root)
		if abs, err := filepath.Abs(root); err == nil {
			extraRootCache = abs
		} else {
			extraRootCache = root
		}
	})
	return extraRootCache
}

// =============================================================================
// Dir Getters (single path, no IO)
// =============================================================================

// GetUserDataDir returns the user's data directory following XDG spec.
// Returns $XDG_DATA_HOME/condatainer or ~/.local/share/condatainer
func GetUserDataDir() string {
	if dataHome := os.Getenv("XDG_DATA_HOME"); dataHome != "" {
		return filepath.Join(dataHome, "condatainer")
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".local", "share", "condatainer")
	}
	return ""
}

// GetUserConfigDir returns the user's config directory following XDG spec.
// Returns $XDG_CONFIG_HOME/condatainer or <real home>/.config/condatainer
func GetUserConfigDir() string {
	if configHome := os.Getenv("XDG_CONFIG_HOME"); configHome != "" {
		return filepath.Join(configHome, "condatainer")
	}
	if home, err := utils.RealHome(); err == nil {
		return filepath.Join(home, ".config", "condatainer")
	}
	return ""
}

// GetUserCacheDir returns the user's cache directory following XDG spec.
// Returns $XDG_CACHE_HOME/condatainer or ~/.cache/condatainer
func GetUserCacheDir() string {
	if cacheHome := os.Getenv("XDG_CACHE_HOME"); cacheHome != "" {
		return filepath.Join(cacheHome, "condatainer")
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".cache", "condatainer")
	}
	return ""
}

// GetUserStateDir returns the user's state directory following XDG spec.
// Returns $XDG_STATE_HOME/condatainer or ~/.local/state/condatainer
func GetUserStateDir() string {
	if stateHome := os.Getenv("XDG_STATE_HOME"); stateHome != "" {
		return filepath.Join(stateHome, "condatainer")
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".local", "state", "condatainer")
	}
	return ""
}

// GetScratchDataDir returns the scratch data directory for HPC systems.
// Returns $SCRATCH/condatainer if SCRATCH is set.
func GetScratchDataDir() string {
	if scratch := os.Getenv("SCRATCH"); scratch != "" {
		return filepath.Join(scratch, "condatainer")
	}
	return ""
}

// GetRootDir returns the installation root directory. It is cached with sync.Once.
//  1. CNT_ROOT, the explicit root a sysadmin sets in a module file.
//  2. Otherwise <dir>, when the executable is in <dir>/bin/ and <dir> is not a standard user or system parent.
func GetRootDir() string {
	rootDirOnce.Do(func() {
		rootDirCache = detectRootDir()
	})
	return rootDirCache
}

// =============================================================================
// Root Detection (internal)
// =============================================================================

var (
	rootDirOnce    sync.Once
	rootDirCache   string
	extraRootOnce  sync.Once
	extraRootCache string
)

func detectRootDir() string {
	// Explicit override: CNT_ROOT sets the root dir directly,
	// bypassing the executable-location heuristic below.
	if root := os.Getenv("CNT_ROOT"); root != "" {
		root = os.ExpandEnv(root)
		if abs, err := filepath.Abs(root); err == nil {
			return abs
		}
		return root
	}

	exe, err := os.Executable()
	if err != nil {
		return ""
	}

	exeDir := filepath.Dir(exe)
	if realExe, err := filepath.EvalSymlinks(exe); err == nil {
		exeDir = filepath.Dir(realExe)
	}

	// Executable must be in <install_dir>/bin/
	if filepath.Base(exeDir) == "bin" {
		parentDir := filepath.Dir(exeDir)
		if !isNonRootParent(parentDir) {
			return parentDir
		}
	}

	return ""
}

// isNonRootParent returns true for standard user/system directories that should
// not be treated as an installation root.
// ContainerRoot is one: the executable is bound into a container under it, so it says nothing about a root.
func isNonRootParent(dir string) bool {
	home, _ := utils.RealHome()
	excludedParents := []string{
		home,
		filepath.Join(home, ".local"),
		"/usr",
		"/usr/local",
		"/opt",
		"/",
		ContainerRoot,
	}
	return slices.Contains(excludedParents, dir)
}

// =============================================================================
// Init
// =============================================================================

// InitDataPaths initializes GlobalDataPaths based on environment and config.
// This should be called after LoadDefaults and LoadSources.
func InitDataPaths() {
	GlobalDataPaths = DataPaths{
		ImagesDirs:        buildImageSearchPaths(),
		HelperScriptsDirs: helperScriptSearchPaths(),
	}
}

// =============================================================================
// Search Path Builders (internal, read)
// =============================================================================

// searchPaths builds the read search order for subdir across every data tier: personal (scratch, user) before shared (CNT_EXTRA_ROOT, root).
//   - Reads go nearest-first and writes furthest-first (see imageWriteDirs).
//   - A build lands as far out as permissions allow, so one copy serves the group.
//   - Someone who wants their own version builds it into their own directory, and it wins for them.
//   - Order within a tier is the same both ways: scratch before user, extra-root before root.
func searchPaths(subdir string) []string {
	var paths []string
	seen := make(map[string]bool)

	addPath := func(dir string) {
		if dir == "" {
			return
		}
		dir = os.ExpandEnv(dir)
		absDir, err := filepath.Abs(dir)
		if err != nil {
			absDir = dir
		}
		if !seen[absDir] {
			seen[absDir] = true
			paths = append(paths, absDir)
		}
	}

	if scratchDir := GetScratchDataDir(); scratchDir != "" {
		addPath(filepath.Join(scratchDir, subdir))
	}
	if userDir := GetUserDataDir(); userDir != "" {
		addPath(filepath.Join(userDir, subdir))
	}
	if extraRoot := GetExtraRootDir(); extraRoot != "" {
		addPath(filepath.Join(extraRoot, subdir))
	}
	if rootDir := GetRootDir(); rootDir != "" {
		addPath(filepath.Join(rootDir, subdir))
	}

	return paths
}

// buildImageSearchPaths builds the search paths for images.
// Priority: scratch → user → CNT_EXTRA_ROOT → root
func buildImageSearchPaths() []string { return searchPaths("images") }

// helperScriptSearchPaths builds the search paths for helper scripts.
//   - Priority: scratch → user → CNT_EXTRA_ROOT → root
//   - Recipes have no equivalent: they come from the catalog's `sources`, not from a data directory.
func helperScriptSearchPaths() []string { return searchPaths("helper-scripts") }

// =============================================================================
// Data Layers
// =============================================================================

// DataLayer identifies which tier a data directory belongs to. The short forms
// (u/r/e) match the -l/--layer vocabulary used by the config commands, so a
// single mental model covers both config files and data directories.
type DataLayer string

const (
	LayerExtraRoot DataLayer = "extra-root" // $CNT_EXTRA_ROOT           (e)
	LayerCntRoot   DataLayer = "cnt-root"   // $CNT_ROOT or <install-dir> (r)
	LayerUser      DataLayer = "user"       // $SCRATCH, else XDG data dir (u)
	LayerProject   DataLayer = "project"    // a project's own cnt-lock/images (p)
	LayerUnknown   DataLayer = "unknown"    // not under any tier root
)

// LayerChoices are the layers a person names, in the order they are read.
var LayerChoices = choice.Set{
	{Name: string(LayerUser), Short: "u"},
	{Name: string(LayerExtraRoot), Short: "e", Aliases: []string{"extraroot", "extra"}},
	{Name: string(LayerCntRoot), Short: "r", Aliases: []string{"cntroot", "root"}},
}

// ParseDataLayer resolves a user-supplied layer name or its short form.
func ParseDataLayer(s string) (DataLayer, error) {
	name, err := LayerChoices.Parse(s)
	if err != nil {
		return "", fmt.Errorf("unknown layer %q: %w", s, err)
	}
	return DataLayer(name), nil
}

// ClassifyDataDir reports which layer a data directory belongs to, by comparing its parent against each tier root.
//   - A directory shared by two tiers (e.g. CNT_ROOT == $SCRATCH/condatainer) is labelled with the shared one, which is what decides whether writes may land there — not with whichever tier reads it first.
//   - Every search path belongs to a tier; LayerUnknown is for a path from elsewhere.
func ClassifyDataDir(path string) DataLayer {
	parent := filepath.Clean(filepath.Dir(filepath.Clean(path)))
	match := func(root string) bool {
		return root != "" && filepath.Clean(root) == parent
	}
	switch {
	case filepath.Base(path) == "images" && filepath.Base(parent) == "cnt-lock":
		return LayerProject
	case match(GetExtraRootDir()):
		return LayerExtraRoot
	case match(GetRootDir()):
		return LayerCntRoot
	case match(GetScratchDataDir()), match(GetUserDataDir()):
		return LayerUser
	}
	return LayerUnknown
}

// LayerOfPath reports the layer a path lies in: the nearest ancestor directory that belongs to a tier, or LayerUnknown.
func LayerOfPath(path string) DataLayer {
	for p := filepath.Clean(path); ; p = filepath.Dir(p) {
		if layer := ClassifyDataDir(p); layer != LayerUnknown {
			return layer
		}
		if parent := filepath.Dir(p); parent == p {
			return LayerUnknown
		}
	}
}

// LayerNote names the layers the paths lie in, as the tail of a message: " (user layer)" or " (user, cnt-root layers)". It is "" when no path is in a known layer.
func LayerNote(paths ...string) string {
	var names []string
	seen := map[DataLayer]bool{}
	for _, path := range paths {
		if layer := LayerOfPath(path); layer != LayerUnknown && !seen[layer] {
			seen[layer] = true
			names = append(names, string(layer))
		}
	}
	switch len(names) {
	case 0:
		return ""
	case 1:
		return " (" + names[0] + " layer)"
	}
	sort.Strings(names)
	return " (" + strings.Join(names, ", ") + " layers)"
}

// FilterDirsByLayer returns the subset of dirs belonging to layer, preserving order.
func FilterDirsByLayer(dirs []string, layer DataLayer) []string {
	var out []string
	for _, d := range dirs {
		if ClassifyDataDir(d) == layer {
			out = append(out, d)
		}
	}
	return out
}

// =============================================================================
// Search Path Getters (public, read)
// =============================================================================

// GetImageSearchPaths returns all paths to search for images.
func GetImageSearchPaths() []string {
	if len(GlobalDataPaths.ImagesDirs) == 0 {
		InitDataPaths()
	}
	return GlobalDataPaths.ImagesDirs
}

// GetHelperScriptSearchPaths returns all paths to search for helper scripts.
func GetHelperScriptSearchPaths() []string {
	if len(GlobalDataPaths.HelperScriptsDirs) == 0 {
		InitDataPaths()
	}
	return GlobalDataPaths.HelperScriptsDirs
}

// GetLibexecDir returns the one directory of the self-provisioned toolchain, or "" when there is none.
//   - CNT_LIBEXEC, when set.
//   - Otherwise <root>/libexec.
//   - Otherwise, with no root, <user data dir>/libexec.
func GetLibexecDir() string {
	if dir := os.Getenv("CNT_LIBEXEC"); dir != "" {
		dir = os.ExpandEnv(dir)
		if abs, err := filepath.Abs(dir); err == nil {
			return abs
		}
		return dir
	}
	if root := GetRootDir(); root != "" {
		return filepath.Join(root, "libexec")
	}
	if u := GetUserDataDir(); u != "" {
		return filepath.Join(u, "libexec")
	}
	return ""
}

// GetCacheSearchPaths returns all personal cache directories to search.
// Cache is always the personal XDG cache dir to avoid cross-user pollution.
func GetCacheSearchPaths() []string {
	dirs := cacheWriteDirs()
	paths := make([]string, len(dirs))
	for i, d := range dirs {
		paths[i] = d.Path
	}
	return paths
}

// =============================================================================
// Write Dir Helpers (internal)
// =============================================================================

// SearchDir is a candidate directory for write operations.
// Personal dirs (scratch, XDG user) are always created on first use via EnsureWritableDir.
// Shared dirs (CNT_EXTRA_ROOT, root): subdirs are created if the parent
// exists, but the parent itself is never auto-created.
type SearchDir struct {
	Path     string
	Personal bool
}

// deduplicateWriteDirs removes duplicate paths, upgrading Personal=false → true when
// the same path appears in both a shared tier (root) and a personal tier (scratch).
// This handles the case where CNT_ROOT or root dir equals $SCRATCH/condatainer.
func deduplicateWriteDirs(dirs []SearchDir) []SearchDir {
	seen := make(map[string]int) // path → index in result
	result := make([]SearchDir, 0, len(dirs))
	for _, d := range dirs {
		if idx, ok := seen[d.Path]; ok {
			if d.Personal && !result[idx].Personal {
				result[idx].Personal = true
			}
		} else {
			seen[d.Path] = len(result)
			result = append(result, d)
		}
	}
	return result
}

// firstWritableDir returns the first writable path from the slice.
//   - Personal dirs are always created on first use (EnsureWritableDir).
//   - Shared dirs are created only if the parent directory already exists — the parent itself is never auto-created, but subdirs (images/, helper-scripts/) are.
func firstWritableDir(dirs []SearchDir) string {
	for _, d := range dirs {
		if d.Personal {
			if utils.EnsureWritableDir(d.Path) {
				return d.Path
			}
		} else {
			if utils.DirExists(filepath.Dir(d.Path)) && utils.EnsureWritableDir(d.Path) {
				return d.Path
			}
		}
	}
	return ""
}

// peekWritableDir returns the path firstWritableDir would pick, without creating anything.
func peekWritableDir(dirs []SearchDir) string {
	for _, d := range dirs {
		if utils.DirExists(d.Path) {
			if utils.CanWriteToDir(d.Path) {
				return d.Path
			}
			continue
		}
		parent := filepath.Dir(d.Path)
		if d.Personal && utils.CanWriteToExistingAncestor(parent) {
			return d.Path
		}
		if !d.Personal && utils.DirExists(parent) && utils.CanWriteToDir(parent) {
			return d.Path
		}
	}
	return ""
}

// PeekWritableImagesDir returns the directory GetWritableImagesDir would pick, without creating it.
func PeekWritableImagesDir() string { return peekWritableDir(imageWriteDirs()) }

// PeekWritableHelperScriptsDir returns the directory GetWritableHelperScriptsDir would pick, without creating it.
func PeekWritableHelperScriptsDir() string { return peekWritableDir(helperWriteDirs()) }

// PeekWritableCacheDir returns the directory GetWritableCacheDir would pick, without creating it.
func PeekWritableCacheDir() string { return peekWritableDir(cacheWriteDirs()) }

// imageWriteDirs returns the ordered write candidates for image directories.
//   - Shared: CNT_EXTRA_ROOT, root.
//   - Personal: scratch, user.
func imageWriteDirs() []SearchDir {
	var dirs []SearchDir
	if extraRoot := GetExtraRootDir(); extraRoot != "" {
		dirs = append(dirs, SearchDir{Path: filepath.Join(extraRoot, "images")})
	}
	if p := GetRootDir(); p != "" {
		dirs = append(dirs, SearchDir{Path: filepath.Join(p, "images")})
	}
	if s := GetScratchDataDir(); s != "" {
		dirs = append(dirs, SearchDir{Path: filepath.Join(s, "images"), Personal: true})
	}
	if u := GetUserDataDir(); u != "" {
		dirs = append(dirs, SearchDir{Path: filepath.Join(u, "images"), Personal: true})
	}
	return deduplicateWriteDirs(dirs)
}

// helperWriteDirs returns the ordered write candidates for helper-scripts directories.
//   - Shared: CNT_EXTRA_ROOT, root.
//   - Personal: scratch, user.
func helperWriteDirs() []SearchDir {
	var dirs []SearchDir
	if extraRoot := GetExtraRootDir(); extraRoot != "" {
		dirs = append(dirs, SearchDir{Path: filepath.Join(extraRoot, "helper-scripts")})
	}
	if p := GetRootDir(); p != "" {
		dirs = append(dirs, SearchDir{Path: filepath.Join(p, "helper-scripts")})
	}
	if s := GetScratchDataDir(); s != "" {
		dirs = append(dirs, SearchDir{Path: filepath.Join(s, "helper-scripts"), Personal: true})
	}
	if u := GetUserDataDir(); u != "" {
		dirs = append(dirs, SearchDir{Path: filepath.Join(u, "helper-scripts"), Personal: true})
	}
	return deduplicateWriteDirs(dirs)
}

// cacheWriteDirs returns the write candidates for cache directories.
// Cache always lives in the personal XDG cache dir ($XDG_CACHE_HOME/condatainer
// or ~/.cache/condatainer) — never in data directories or shared roots.
func cacheWriteDirs() []SearchDir {
	if u := GetUserCacheDir(); u != "" {
		return []SearchDir{{Path: u, Personal: true}}
	}
	return nil
}

// =============================================================================
// Write Dir Resolvers (public)
// =============================================================================

// GetWritableImagesDir returns the first writable images directory.
//   - In a shared dir (CNT_EXTRA_ROOT, root) it is created when the root itself exists.
//   - Personal dirs (scratch, user) are created on first use.
func GetWritableImagesDir() (string, error) {
	dirs := imageWriteDirs()
	if dir := firstWritableDir(dirs); dir != "" {
		return dir, nil
	}
	paths := make([]string, len(dirs))
	for i, d := range dirs {
		paths[i] = d.Path
	}
	return "", fmt.Errorf("no writable images directory found (searched: %v)", paths)
}

// GetWritableHelperScriptsDir returns the first writable helper scripts directory.
//   - In a shared dir (CNT_EXTRA_ROOT, root) it is created when the root itself exists.
//   - Personal dirs (scratch, user) are created on first use.
func GetWritableHelperScriptsDir() (string, error) {
	dirs := helperWriteDirs()
	if dir := firstWritableDir(dirs); dir != "" {
		return dir, nil
	}
	paths := make([]string, len(dirs))
	for i, d := range dirs {
		paths[i] = d.Path
	}
	return "", fmt.Errorf("no writable helper scripts directory found (searched: %v)", paths)
}

// GetWritableHelperScriptsDirIn returns the first writable helper scripts directory belonging to one data layer.
//   - Only LayerUser can hold two directories. They resolve in write order, scratch before user.
func GetWritableHelperScriptsDirIn(layer DataLayer) (string, error) {
	var candidates []SearchDir
	for _, d := range helperWriteDirs() {
		if ClassifyDataDir(d.Path) == layer {
			candidates = append(candidates, d)
		}
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("no helper scripts directory belongs to the %s layer", layer)
	}
	if dir := firstWritableDir(candidates); dir != "" {
		return dir, nil
	}
	paths := make([]string, len(candidates))
	for i, d := range candidates {
		paths[i] = d.Path
	}
	return "", fmt.Errorf("no writable helper scripts directory in the %s layer (searched: %v)", layer, paths)
}

// WritableHelperLayers returns the layers with a helper scripts directory the user could write, without creating anything.
//   - Order: extra-root, cnt-root, user.
func WritableHelperLayers() []DataLayer {
	var layers []DataLayer
	for _, layer := range []DataLayer{LayerExtraRoot, LayerCntRoot, LayerUser} {
		var candidates []SearchDir
		for _, d := range helperWriteDirs() {
			if ClassifyDataDir(d.Path) == layer {
				candidates = append(candidates, d)
			}
		}
		if peekWritableDir(candidates) != "" {
			layers = append(layers, layer)
		}
	}
	return layers
}

// GetWritableCacheDir returns the writable personal cache directory
// ($XDG_CACHE_HOME/condatainer or ~/.cache/condatainer) — never a shared dir.
func GetWritableCacheDir() (string, error) {
	dirs := cacheWriteDirs()
	if dir := firstWritableDir(dirs); dir != "" {
		return dir, nil
	}
	return "", fmt.Errorf("no writable cache directory found")
}

// =============================================================================
// Finders
// =============================================================================

// FindHelperScript searches all helper script paths for a script by name.
// Returns the full path to the script if found.
func FindHelperScript(name string) (string, error) {
	for _, dir := range GetHelperScriptSearchPaths() {
		candidate := filepath.Join(dir, name)
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("helper script not found: %s", name)
}

// FindBaseImage searches all image paths for the base image.
// Returns the full path if found, empty string otherwise.
func FindBaseImage() string {
	fileName := BaseImageFileName()
	if fileName == "" {
		return ""
	}
	for _, dir := range GetImageSearchPaths() {
		if candidate := filepath.Join(dir, fileName); fileExists(candidate) {
			return candidate
		}
	}
	return ""
}

// =============================================================================
// Utilities
// =============================================================================

// DirExists checks if a directory exists and is a directory.
func DirExists(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.IsDir()
}

// GetHelperStateDir returns the per-ID helper state directory on NFS.
//   - Each helper run writes its ready/messages/done files under this path.
//   - Path: ~/.local/state/condatainer/helper/{id}/
func GetHelperStateDir(id string) string {
	stateDir := GetUserStateDir()
	if stateDir == "" {
		return ""
	}
	return filepath.Join(stateDir, "helper", id)
}

// GetHelperHistoryPath returns the path to the JSONL helper run history file.
// Path: ~/.local/state/condatainer/helper-history.jsonl
func GetHelperHistoryPath() string {
	stateDir := GetUserStateDir()
	if stateDir == "" {
		return ""
	}
	return filepath.Join(stateDir, "helper-history.jsonl")
}

// GetFileBookmarksPath returns the path to the JSON file storing the dashboard's
// file-browser bookmarks.
// Path: ~/.local/state/condatainer/file-bookmarks.json
func GetFileBookmarksPath() string {
	stateDir := GetUserStateDir()
	if stateDir == "" {
		return ""
	}
	return filepath.Join(stateDir, "file-bookmarks.json")
}

// GetHelperBookmarksPath returns the path to the JSON file storing the
// dashboard's bookmarked (starred) helper names.
// Path: ~/.local/state/condatainer/helper-bookmarks.json
func GetHelperBookmarksPath() string {
	stateDir := GetUserStateDir()
	if stateDir == "" {
		return ""
	}
	return filepath.Join(stateDir, "helper-bookmarks.json")
}

// ServerState is the JSON written to the server PID file (NFS-visible).
type ServerState struct {
	Host   string `json:"host"`
	Port   int    `json:"port"`
	PID    int    `json:"pid"`
	Daemon bool   `json:"daemon"` // Saved for 'server restart' using same daemon mode.
}

// Proc is the process of the server.
func (s ServerState) Proc() nodeproc.Proc {
	return nodeproc.Proc{Host: s.Host, PID: s.PID, Command: "_server_daemon"}
}

// GetServerTokenPath returns the path to the dashboard token file, which every server of this user shares.
// Path: ~/.local/state/condatainer/server.token
func GetServerTokenPath() string {
	stateDir := GetUserStateDir()
	if stateDir == "" {
		return ""
	}
	return filepath.Join(stateDir, "server.token")
}

// GetServerPidFilePath returns the path to the server PID/state file for the current host.
// Path: ~/.local/state/condatainer/server-{hostname}.pid
// Per-host files allow NFS home dirs shared across login nodes without conflicts.
func GetServerPidFilePath() string {
	stateDir := GetUserStateDir()
	if stateDir == "" {
		return ""
	}
	host, _ := os.Hostname()
	if host == "" {
		host = "local"
	}
	return filepath.Join(stateDir, "server-"+host+".pid")
}

// GetServerLogPath returns the path to the server log file for the current host.
// Path: ~/.local/state/condatainer/server-{hostname}.log
func GetServerLogPath() string {
	host, _ := os.Hostname()
	if host == "" {
		host = "local"
	}
	return GetServerLogPathForHost(host)
}

// GetServerLogPathForHost returns the path to the server log file for the given host.
// Path: ~/.local/state/condatainer/server-{host}.log
// Since the state dir is on NFS, this works for any login node.
func GetServerLogPathForHost(host string) string {
	stateDir := GetUserStateDir()
	if stateDir == "" {
		return ""
	}
	return filepath.Join(stateDir, "server-"+host+".log")
}

// GetServerWorkerLogPath returns the path to the socket worker's log file for the current host.
// Path: ~/.local/state/condatainer/server-worker-{hostname}.log
func GetServerWorkerLogPath() string {
	stateDir := GetUserStateDir()
	if stateDir == "" {
		return ""
	}
	host, _ := os.Hostname()
	if host == "" {
		host = "local"
	}
	return filepath.Join(stateDir, "server-worker-"+host+".log")
}

// GetRunningServerPort returns the port of the server that runs on this host, or 0 when none does.
// A server that was killed leaves its PID file, so the process is checked too.
func GetRunningServerPort() int {
	pidFile := GetServerPidFilePath()
	if pidFile == "" {
		return 0
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return 0
	}
	var ss ServerState
	if err := json.Unmarshal(data, &ss); err != nil || !ss.Proc().RunsHere() {
		return 0
	}
	return ss.Port
}

// GetServerSavedPortPath returns the path to the shared saved-port file.
// Path: ~/.local/state/condatainer/server.port
// It holds the port of the first start, or the last one given with --port, so later starts
// on any login node use the same one.
func GetServerSavedPortPath() string {
	stateDir := GetUserStateDir()
	if stateDir == "" {
		return ""
	}
	return filepath.Join(stateDir, "server.port")
}

// ReadSavedServerPort reads the port saved by an earlier start.
// Returns 0 if no port has been saved or the file cannot be read.
func ReadSavedServerPort() int {
	path := GetServerSavedPortPath()
	if path == "" {
		return 0
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// SaveServerPort writes port to the shared saved-port file so it is reused on
// subsequent "server start" calls without --port.
func SaveServerPort(port int) error {
	path := GetServerSavedPortPath()
	if path == "" {
		return fmt.Errorf("cannot determine state directory")
	}
	dir := filepath.Dir(path)
	if err := utils.MkdirAllShared(dir); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(strconv.Itoa(port)+"\n"), utils.PermFile); err != nil {
		return err
	}
	utils.ShareWithParentGroup(path)
	return nil
}

// ListServerPidFiles returns paths to all server-*.pid files in the user state directory.
//   - Each file corresponds to a login node that may have (or have had) a server running.
//   - On NFS home dirs shared across login nodes, this reveals servers on other nodes.
func ListServerPidFiles() []string {
	stateDir := GetUserStateDir()
	if stateDir == "" {
		return nil
	}
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		return nil
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), "server-") && strings.HasSuffix(e.Name(), ".pid") {
			files = append(files, filepath.Join(stateDir, e.Name()))
		}
	}
	return files
}

// GetWritableImagesDirIn returns the first writable images directory belonging to one data layer.
//   - A layer, not a path, is the only placement control the store offers.
//   - A layer name is local: LayerUser is $SCRATCH on one machine and the XDG data dir on another. So it is a choice made here and never recorded.
//   - Only LayerUser can hold two directories. They resolve in write order, scratch before user.
func GetWritableImagesDirIn(layer DataLayer) (string, error) {
	var candidates []SearchDir
	for _, d := range imageWriteDirs() {
		if ClassifyDataDir(d.Path) == layer {
			candidates = append(candidates, d)
		}
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("no images directory belongs to the %s layer", layer)
	}
	if dir := firstWritableDir(candidates); dir != "" {
		return dir, nil
	}
	paths := make([]string, len(candidates))
	for i, d := range candidates {
		paths[i] = d.Path
	}
	return "", fmt.Errorf("no writable images directory in the %s layer (searched: %v)", layer, paths)
}
