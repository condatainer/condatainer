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
	// WritableOverlays are the writable overlays helpers use, which no pin can cover.
	WritableOverlays []string `json:"writable_overlays,omitempty"`
	// UnpinnedHelperOverlays and ManualPinUsage are the same two
	// usageIndex-derived signals project/orchestrate.Lock returns.
	UnpinnedHelperOverlays []string            `json:"unpinned_helper_overlays,omitempty"`
	ManualPinUsage         map[string][]string `json:"manual_pin_usage,omitempty"`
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
	unpinnedOverlays, err := UnpinnedHelperOverlays(root, l)
	if err != nil {
		return nil, err
	}
	usage, err := ManualPinUsage(root, l)
	if err != nil {
		return nil, err
	}
	writable, err := WritableOverlays(root)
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
		HasProject:             true,
		Root:                   root,
		PinCount:               len(l.Pins),
		NoBase:                 !based,
		Problems:               problems,
		Unpinned:               unpinnedRequests(l, verified, scanned),
		StalePins:              lock.StalePins(l, scanned),
		Findings:               scanned.Findings,
		ChangedFiles:           ChangedFiles(root, l, verified),
		WritableOverlays:       writable,
		UnpinnedHelperOverlays: unpinnedOverlays,
		ManualPinUsage:         usage,
		SymlinkedScripts:       scanned.SymlinkedScripts,
		SymlinkedDirs:          scanned.SymlinkedDirs,
		UnreadGitignores:       unread,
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

// usageIndex maps each pin key a helper's recorded overlays would address to the sorted helper names that used it.
//   - UnpinnedHelperOverlays and ManualPinUsage read it.
//   - An overlay that can never be pinned contributes no key.
func usageIndex(root string) (map[string][]string, error) {
	all, err := helperhistory.ListAll(root)
	if err != nil {
		return nil, err
	}

	sets := map[string]map[string]bool{} // pin key -> set of helper names
	add := func(pinKey, helperName string) {
		set := sets[pinKey]
		if set == nil {
			set = map[string]bool{}
			sets[pinKey] = set
		}
		set[helperName] = true
	}

	for helperName, byLocation := range all {
		for location, combos := range byLocation {
			for _, combo := range combos {
				mounted := append(slices.Clone(combo.Required), combo.Overlays...)
				mounted = slices.AppendSeq(mounted, maps.Values(combo.Slots))
				for _, overlay := range mounted {
					if pinKey, ok := classifyOverlay(overlay, location); ok {
						add(pinKey, helperName)
					}
				}
			}
			// The frozen env.sqf autoloaded at this location, if any, is
			// folded in for free — it isn't a fourth, special case, just
			// another KindPath candidate once resolved to a path.
			if pinKey, ok := frozenEnvKey(root, location); ok {
				add(pinKey, helperName)
			}
		}
	}

	out := make(map[string][]string, len(sets))
	for pinKey, set := range sets {
		names := make([]string, 0, len(set))
		for name := range set {
			names = append(names, name)
		}
		sort.Strings(names)
		out[pinKey] = names
	}
	return out, nil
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

// WritableOverlays lists the writable overlays under root that helpers use, sorted. One has no identity, so what it holds is not pinned until it is frozen.
//   - It is the environment .img of a folder a helper ran in, and an .img a recorded run added.
func WritableOverlays(root string) ([]string, error) {
	all, err := helperhistory.ListAll(root)
	if err != nil {
		return nil, err
	}
	found := map[string]bool{}
	add := func(path string) {
		if rel, ok := underRoot(root, path); ok && utils.IsImg(path) && utils.FileExists(path) {
			found[rel] = true
		}
	}
	for _, byLocation := range all {
		for location, combos := range byLocation {
			dir := filepath.Join(root, filepath.FromSlash(location))
			add(utils.FindEnvOverlay("", dir))
			for _, combo := range combos {
				for _, overlay := range combo.Overlays {
					if file := withoutMode(overlay); !filepath.IsAbs(file) {
						add(filepath.Join(dir, file))
					}
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(found)), nil
}

// UnpinnedHelperOverlays is usageIndex's keys with no pin that could be pinned as they are — a suggestion, never a fallback.
//   - A name is suggested only when an overlay of exactly that name is installed. A short name says the version does not matter.
//   - It never writes a pin and never becomes a scan Finding.
func UnpinnedHelperOverlays(root string, l *lock.Lock) ([]string, error) {
	index, err := usageIndex(root)
	if err != nil {
		return nil, err
	}
	installed, err := image.ScanOverlays(image.ScanOptions{})
	if err != nil {
		return nil, err
	}
	var out []string
	for pinKey := range index {
		if _, pinned := l.Pins[pinKey]; pinned {
			continue
		}
		if !strings.HasPrefix(pinKey, lock.PathPrefix) {
			dep, err := module.ParseDep(pinKey)
			if err != nil || dep.String() != dep.NameVersion() || len(installed[dep.NameVersion()]) == 0 {
				continue
			}
		}
		out = append(out, pinKey)
	}
	sort.Strings(out)
	return out, nil
}

// ManualPinUsage reports, for every manual pin, which helpers have a
// recorded combination using it — a fact, never a verdict. An absent (nil)
// entry never means "unused," only "no recorded helper usage": a cold-start
// or infrequently run helper looks the same either way, and only a person
// weighing which helpers actually matter can tell those apart.
func ManualPinUsage(root string, l *lock.Lock) (map[string][]string, error) {
	index, err := usageIndex(root)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]string, len(l.Pins))
	for pinKey, entry := range l.Pins {
		if !entry.Manual {
			continue
		}
		out[pinKey] = index[pinKey]
	}
	return out, nil
}
