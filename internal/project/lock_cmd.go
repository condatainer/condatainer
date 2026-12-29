package project

import (
	"maps"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact/key"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper/helperhistory"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/utils"
)

// ProjectStatus is a plain, read-only view of a project — the CLI's
// `project status` and the dashboard's status panel both read this, so the
// two never describe a project's state two different ways.
type ProjectStatus struct {
	HasProject bool   `json:"has_project"`
	Root       string `json:"root,omitempty"`
	PinCount   int    `json:"pin_count"`
	// NoBase reports that the project pins no base image.
	NoBase bool `json:"no_base,omitempty"`
	// Problems are the pins whose records in the lock are missing or damaged.
	Problems []string `json:"problems,omitempty"`
	// Unpinned lists #DEP:-derived declarations with no pin yet.
	Unpinned []string `json:"unpinned,omitempty"`
	// StalePins are the pins no script declares.
	StalePins []string `json:"stale_pins,omitempty"`
	// Findings are the declarations and headers of the scripts that cannot be pinned as written.
	Findings []lock.Finding `json:"findings,omitempty"`
	// ChangedFiles are the project files that differ from their pins.
	ChangedFiles []string `json:"changed_files,omitempty"`
	// HelperOverlays are the overlays the project's helpers used.
	HelperOverlays []HelperOverlay `json:"helper_overlays,omitempty"`
	// SymlinkedScripts and SymlinkedDirs are the symlinks the scan skipped.
	SymlinkedScripts []string `json:"symlinked_scripts,omitempty"`
	SymlinkedDirs    []string `json:"symlinked_dirs,omitempty"`
	// UnreadGitignores says why each `.gitignore` that cannot be read failed. Its rules are not applied.
	UnreadGitignores []string `json:"unread_gitignores,omitempty"`
}

// StatusAt reads status for the project rooted exactly at root — no walking
// up to an ancestor. root must already contain cnt-lock/; ErrNoProject
// otherwise (matching lock.RootAt).
func StatusAt(root string) (*ProjectStatus, error) {
	if _, err := lock.RootAt(root); err != nil {
		return nil, err
	}
	l, err := lock.Load(root)
	if err != nil {
		return nil, err
	}
	return statusAt(root, l)
}

// statusAt is Status/StatusAt's shared body once a root and its loaded lock
// are already in hand — the only difference between the two is how that
// root was found.
func statusAt(root string, l *lock.Lock) (*ProjectStatus, error) {
	var unread []string
	scanned, err := lock.Scan(root, lock.ScanOptions{Unread: func(err error) { unread = append(unread, err.Error()) }})
	if err != nil {
		return nil, err
	}
	helperOverlays, err := HelperOverlays(root, l)
	if err != nil {
		return nil, err
	}
	verified, found := lock.Verify(root, l)
	var problems []string
	for _, problem := range lock.WithoutGaps(found) {
		problems = append(problems, problem.String())
	}
	_, based := l.Pins[lock.BaseKey]
	return &ProjectStatus{
		HasProject:       true,
		Root:             root,
		PinCount:         len(l.Pins),
		NoBase:           !based,
		Problems:         problems,
		Unpinned:         unpinnedRequests(l, verified, scanned),
		StalePins:        lock.StalePins(l, scanned),
		Findings:         scanned.Findings,
		ChangedFiles:     ChangedFiles(root, l, verified),
		HelperOverlays:   helperOverlays,
		SymlinkedScripts: scanned.SymlinkedScripts,
		SymlinkedDirs:    scanned.SymlinkedDirs,
		UnreadGitignores: unread,
	}, nil
}

// unpinnedRequests lists pinnable declarations with no pin yet, without
// mutating the lock the way lock.Reconcile does — Status only ever reads.
func unpinnedRequests(l *lock.Lock, verified *lock.Verified, scanned *lock.ScanResult) []string {
	var out []string
	for _, request := range scanned.Requests {
		if !request.Kind.Pinnable() {
			continue
		}
		if _, _, ok := lock.MatchPin(l, verified, request); !ok {
			out = append(out, request.Declaration())
		}
	}
	sort.Strings(out)
	return out
}

// ChangedFiles lists the root-relative files that are there and are not what the lock pins at their path, sorted.
//   - A file is accepted as a run accepts it, under the lock's match mode.
//   - A missing file is not listed. A symlink or a folder in its place is.
//   - verified is the verification of l the caller already made.
func ChangedFiles(root string, l *lock.Lock, verified *lock.Verified) []string {
	var out []string
	for _, key := range l.Requests() {
		rel, isPath := strings.CutPrefix(key, lock.PathPrefix)
		if !isPath {
			continue
		}
		artifact, ok := l.Pins[key].For(meta.NativeArch())
		if !ok {
			continue
		}
		entry, ok := verified.Entries[artifact]
		if !ok {
			continue
		}
		at := filepath.Join(root, filepath.FromSlash(rel))
		if !utils.FileExists(at) && Obstacle(at) == "" {
			continue
		}
		keys := meta.Keys{Identity: entry.Identity, Equiv: entry.Equiv}
		if _, same := LookupAt(at, entry.Manifest.Name, keys, l.Match.Normalize()); !same {
			out = append(out, rel)
		}
	}
	sort.Strings(out)
	return out
}

// UnpublishedFrozenEnv lists pinned frozen-environment artifacts with no
// recorded remote — what `project lock`'s old noteUnpublished checked for,
// minus the printing: each caller (CLI text, SSE stream) decides how to
// show it.
func UnpublishedFrozenEnv(l *lock.Lock, pinned []*lock.Pinned) []string {
	var out []string
	for _, p := range pinned {
		if p.Identity.Scheme == string(key.PayloadTreeV1) && len(l.Remotes[p.Artifact]) == 0 {
			out = append(out, p.Artifact)
		}
	}
	return out
}

// HelperOverlay is an overlay the helpers of a project used.
type HelperOverlay struct {
	// Overlay is the pin key that covers it, or would.
	Overlay string `json:"overlay"`
	// Helpers are the names of the helpers that used it, sorted.
	Helpers []string `json:"helpers"`
	Pinned  bool     `json:"pinned"`
	// Writable marks an environment .img, which no pin can cover until it is frozen.
	Writable bool `json:"writable,omitempty"`
}

// HelperOverlays lists the overlays the shared history of root records for its helpers, sorted.
//   - A name is listed when it is pinned, or when an overlay of exactly that name is installed. A short name says the version does not matter.
//   - A name with no distro also means the overlay of the project's distro.
//   - The environment of a folder a helper ran in is listed too, both its env.sqf and its .img.
//   - An overlay outside the project is left out, since no pin can cover it.
func HelperOverlays(root string, l *lock.Lock) ([]HelperOverlay, error) {
	all, err := helperhistory.ListAll(root)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	installed, err := image.ScanOverlays(image.ScanOptions{})
	if err != nil {
		return nil, err
	}
	distro := lock.BaseDistro(root, l.Pins[lock.BaseKey])
	if distro == "" {
		distro = config.ResolvedDefaultDistro()
	}

	used := map[string]map[string]bool{} // pin key -> set of helper names
	add := func(pinKey, helperName string) {
		if used[pinKey] == nil {
			used[pinKey] = map[string]bool{}
		}
		used[pinKey][helperName] = true
	}
	writable := func(file, helperName string) {
		if rel, ok := underRoot(root, file); ok && utils.IsImg(file) && utils.FileExists(file) {
			add(lock.PathPrefix+rel, helperName)
		}
	}
	for helperName, byLocation := range all {
		for location, combos := range byLocation {
			dir := filepath.Join(root, filepath.FromSlash(location))
			writable(utils.FindEnvOverlay("", dir), helperName)
			if pinKey, ok := frozenEnvKey(root, location); ok {
				add(pinKey, helperName)
			}
			for _, combo := range combos {
				for _, overlay := range combo.Overlays {
					if file := withoutMode(overlay); !filepath.IsAbs(file) {
						writable(filepath.Join(dir, file), helperName)
					}
				}
				mounted := append(slices.Clone(combo.Required), combo.Overlays...)
				mounted = slices.AppendSeq(mounted, maps.Values(combo.Slots))
				for _, overlay := range mounted {
					pinKey, ok := classifyOverlay(overlay, location)
					if ok && !strings.HasPrefix(pinKey, lock.PathPrefix) {
						pinKey, ok = exactName(pinKey, distro, l, installed)
					}
					if ok {
						add(pinKey, helperName)
					}
				}
			}
		}
	}

	out := make([]HelperOverlay, 0, len(used))
	for _, pinKey := range slices.Sorted(maps.Keys(used)) {
		_, pinned := l.Pins[pinKey]
		out = append(out, HelperOverlay{
			Overlay: pinKey, Helpers: slices.Sorted(maps.Keys(used[pinKey])),
			Pinned: pinned, Writable: utils.IsImg(pinKey),
		})
	}
	return out, nil
}

// exactName is the full name of the overlay a recorded name means: the name itself, else the name under distro.
//   - It is false when neither is pinned nor installed under exactly that name.
func exactName(name, distro string, l *lock.Lock, installed map[string][]string) (string, bool) {
	dep, err := module.ParseDep(name)
	if err != nil || dep.String() != dep.NameVersion() {
		return "", false
	}
	for _, full := range []string{dep.NameVersion(), distro + "/" + dep.NameVersion()} {
		if _, pinned := l.Pins[full]; pinned || len(installed[full]) > 0 {
			return full, true
		}
	}
	return "", false
}

// classifyOverlay computes overlay's pin key from the root-relative location it was
// recorded from, or reports that nothing could pin it.
//
//   - A catalog name/version (no overlay extension) is its own key.
//   - A project-relative path that stays under the root once joined with location is a KindPath key.
//   - An absolute path, a writable .img or an escaping path is never pinnable and contributes no key.
//   - A :ro or :rw suffix is not part of the overlay.
func classifyOverlay(overlay, location string) (string, bool) {
	overlay = withoutMode(overlay)
	if !utils.IsOverlay(overlay) {
		return overlay, true
	}
	if utils.IsImg(overlay) || filepath.IsAbs(overlay) {
		return "", false
	}
	candidate := path.Clean(path.Join(location, filepath.ToSlash(overlay)))
	if candidate == ".." || strings.HasPrefix(candidate, "../") {
		return "", false
	}
	return lock.PathPrefix + candidate, true
}

// withoutMode is overlay without its :ro or :rw suffix.
func withoutMode(overlay string) string {
	return strings.TrimSuffix(strings.TrimSuffix(overlay, ":ro"), ":rw")
}

// frozenEnvKey is the KindPath key of location's frozen env.sqf, which a writable .img on top leaves to be pinned.
func frozenEnvKey(root, location string) (string, bool) {
	dir := filepath.Join(root, filepath.FromSlash(location))
	snapshot := container.FindEnvSnapshot(dir)
	if snapshot == "" {
		return "", false
	}
	rel, ok := underRoot(root, snapshot)
	return lock.PathPrefix + rel, ok
}

// underRoot is path relative to root, slash-separated, and false for a path outside it.
func underRoot(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return "", false
	}
	rel = filepath.ToSlash(rel)
	return rel, rel != ".." && !strings.HasPrefix(rel, "../")
}
