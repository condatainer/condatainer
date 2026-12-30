package project

import (
	"path"

	"github.com/condatainer/condatainer/internal/artifact/capsule"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/store"
)

// BuildUse is why the lock needs a build the project keeps.
type BuildUse string

const (
	// UseNone is a build nothing names.
	UseNone BuildUse = ""
	// UsePinned is a build a pin names.
	UsePinned BuildUse = "pinned"
	// UseStandIn is a build a pin resolves to in place of the one it names.
	UseStandIn BuildUse = "equivalent"
	// UseHistory is a build only an earlier lock names.
	UseHistory BuildUse = "history"
)

// KeptBuild is one build in the project's own store.
type KeptBuild struct {
	store.Candidate
	Use BuildUse
	// Recorded reports that the lock records a registry that holds this build.
	Recorded bool
}

// KeptBuilds lists the builds the project at root keeps, each with what the lock says of it.
//   - older are the entry names of the artifacts earlier locks pin, as HistoryNames adds them. It may be nil.
//   - A file that cannot be verified is an issue, not a build.
func KeptBuilds(root string, l *lock.Lock, verified *lock.Verified, older map[string]bool) ([]KeptBuild, []store.Issue) {
	report := store.Scan(store.ScanOptions{Dirs: []string{lock.ImagesPath(root)}, Stored: true, Uncached: true})

	pinned, standIns := map[string]bool{}, map[string]bool{}
	PinNames(l, pinned)
	match := l.Match.Normalize()
	for _, pin := range l.Pins {
		for _, artifact := range pin.Paths() {
			entry, ok := verified.Entries[artifact]
			if !ok {
				continue
			}
			keys := meta.Keys{Identity: entry.Identity, Equiv: entry.Equiv}
			if found, ok := LookupLocalUncached(entry.Manifest.Name, keys, match, lock.SearchDirs(root)); ok {
				standIns[found.Path] = true
			}
		}
	}

	builds := make([]KeptBuild, 0, len(report.Candidates))
	for _, candidate := range report.Candidates {
		name := capsule.EntryName(candidate.Name, candidate.Identity.Digest())
		build := KeptBuild{Candidate: candidate, Recorded: len(l.Remotes[lock.EntryPath(name)]) > 0}
		switch {
		case pinned[name]:
			build.Use = UsePinned
		case standIns[candidate.Path]:
			build.Use = UseStandIn
		case older[name]:
			build.Use = UseHistory
		}
		builds = append(builds, build)
	}
	return builds, report.Issues
}

// PinNames adds to names the entry name of every artifact l pins, on any architecture.
func PinNames(l *lock.Lock, names map[string]bool) {
	for _, pin := range l.Pins {
		for _, artifact := range pin.Paths() {
			names[path.Base(artifact)] = true
		}
	}
}
