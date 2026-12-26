package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/image/producer"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// ErrUnscoped reports a destructive GC that named no store to act on.
var ErrUnscoped = errors.New("deleting requires a store to act on")

// StagingGrace is how long an abandoned .part file is left before GC reports
// it. Fixed rather than configurable: it is crash recovery, not retention
// policy, and the only question it answers is whether a producer could still be
// writing. A day is far past any real build's publication step.
const StagingGrace = 24 * time.Hour

// Basis names the timestamp that decided an entry's age.
type Basis string

const (
	BasisAtime Basis = "atime"
	BasisMtime Basis = "mtime"
	BasisCtime Basis = "ctime"
)

// Collectable is one store entry old enough and free enough to delete.
type Collectable struct {
	Path     string      `json:"path"`
	Root     string      `json:"root"`
	Name     string      `json:"name"`
	Identity meta.KeyRef `json:"identity"`
	Size     int64       `json:"size"`
	// Age is measured from Basis, the newest of the three timestamps.
	Age   time.Duration `json:"age"`
	Basis Basis         `json:"basis"`
	// Staging marks an abandoned .part rather than a published entry.
	Staging bool `json:"staging,omitempty"`
	// Removed is set by an applied run.
	Removed bool `json:"removed,omitempty"`
}

// Retained is one entry GC will not touch, and why.
type Retained struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
	// Root, Name, Identity and Size describe a verified entry. A partial file has
	// only the root and size, and an entry that could not be read has none.
	Root     string      `json:"root,omitempty"`
	Name     string      `json:"name,omitempty"`
	Identity meta.KeyRef `json:"identity,omitzero"`
	Size     int64       `json:"size,omitempty"`
	// Age and Basis are set when the entry is kept for its age.
	Age   time.Duration `json:"age,omitempty"`
	Basis Basis         `json:"basis,omitempty"`
	// Invalid marks an entry that could not be verified, so no grace frees it.
	Invalid bool `json:"invalid,omitempty"`
	// Failed marks an entry a deletion was to take and did not.
	Failed bool `json:"failed,omitempty"`
}

// GCReport is one pass over the selected stores.
type GCReport struct {
	// Dirs are the image roots examined, in the order they were scanned.
	Dirs        []string      `json:"dirs"`
	Grace       time.Duration `json:"grace"`
	Applied     bool          `json:"applied"`
	Collectable []Collectable `json:"collectable,omitempty"`
	Retained    []Retained    `json:"retained,omitempty"`
	// Reclaimable is the total size of Collectable, whether or not it was freed.
	Reclaimable int64 `json:"reclaimable"`

	// seen holds each file as it was before this pass read any, and at is when.
	seen map[string]os.FileInfo
	at   time.Time
}

// GCOptions selects the stores and the retention rule.
type GCOptions struct {
	// Dirs are image roots to examine. Empty means every writable configured
	// root, which is what an unscoped report walks.
	Dirs []string
	// Grace is the age below which nothing is collectable. Zero uses the
	// configured store_gc_grace.
	Grace time.Duration
	// Apply deletes rather than reporting. It refuses an empty Dirs.
	Apply bool
	// After is the report that was shown for this deletion. Ages are taken from it,
	// since making it read the entries, which may have refreshed their access times.
	After *GCReport
	// now is injected for tests.
	now time.Time
}

// GC reports what could be reclaimed from the selected stores, and with Apply set, reclaims it.
//   - Report and apply are one traversal, so the lock taken to judge an entry is still held when it is unlinked.
//   - A separate apply run repeats the judgement, except the ages, which come from the report in After.
//   - Files are stat'd before the scan reads any, or that read would count as a use.
//   - Only a deletion reads the file again. A report that did would refresh the access time the next run judges.
//   - Every uncertainty retains: an entry that cannot be opened, locked, stat'd or validated stays.
func GC(opts GCOptions) (*GCReport, error) {
	if opts.Apply && len(opts.Dirs) == 0 {
		return nil, ErrUnscoped
	}
	grace := opts.Grace
	if grace <= 0 {
		grace = GCGrace()
	}
	dirs := opts.Dirs
	if len(dirs) == 0 {
		dirs = writableRoots()
	}

	now, seen := opts.now, map[string]os.FileInfo(nil)
	if opts.After != nil {
		now, seen = opts.After.at, opts.After.seen
	} else {
		if now.IsZero() {
			now = time.Now()
		}
		seen = statStores(dirs)
	}

	report := &GCReport{Dirs: dirs, Grace: grace, Applied: opts.Apply, seen: seen, at: now}
	verified, invalid := scanByPath(dirs)
	for _, root := range dirs {
		storeDir := filepath.Join(root, DirName)
		entries, err := os.ReadDir(storeDir)
		if err != nil {
			if !os.IsNotExist(err) {
				report.Retained = append(report.Retained, Retained{Path: storeDir, Reason: err.Error()})
			}
			continue
		}
		for _, entry := range entries {
			// A lock, or a file someone left there, is not an entry.
			if entry.IsDir() || filepath.Ext(entry.Name()) != ".sqf" && !strings.HasSuffix(entry.Name(), producer.PreparedSuffix) {
				continue
			}
			path := filepath.Join(storeDir, entry.Name())
			collectable, retained := judge(path, root, seen[path], verified, invalid, grace, now)
			if retained != nil {
				retained.Failed = opts.After != nil && opts.After.collects(path)
				report.Retained = append(report.Retained, *retained)
				continue
			}
			if opts.Apply {
				failed := Retained{Path: path, Root: root, Name: collectable.Name, Identity: collectable.Identity, Size: collectable.Size, Failed: true}
				if !collectable.Staging {
					if failed.Reason = reread(path, root); failed.Reason != "" {
						failed.Invalid = true
						report.Retained = append(report.Retained, failed)
						continue
					}
				}
				if err := removeLocked(path); err != nil {
					failed.Reason = deleteFailure(err)
					report.Retained = append(report.Retained, failed)
					continue
				}
				collectable.Removed = true
			}
			report.Reclaimable += collectable.Size
			report.Collectable = append(report.Collectable, *collectable)
		}
	}
	sort.SliceStable(report.Collectable, func(i, j int) bool {
		return report.Collectable[i].Size > report.Collectable[j].Size
	})
	sort.Slice(report.Retained, func(i, j int) bool { return report.Retained[i].Path < report.Retained[j].Path })
	return report, nil
}

// collects reports whether the report lists path as deletable.
func (r *GCReport) collects(path string) bool {
	return slices.ContainsFunc(r.Collectable, func(entry Collectable) bool { return entry.Path == path })
}

// deleteFailure words why an unlink failed, without the path that the entry already carries.
func deleteFailure(err error) string {
	if bad := (*os.PathError)(nil); errors.As(err, &bad) {
		err = bad.Err
	}
	return "cannot be deleted: " + err.Error()
}

// judge decides one file's fate, returning exactly one of the two.
//   - before is the file as it was before this client read it, or nil. It gives the age while the file is unchanged.
//   - An entry the scan could not verify is kept whatever its age. It is a repair job, not garbage.
//   - The lock is the only check that can say "a container is using this" or "someone pinned this".
func judge(path, root string, before os.FileInfo, verified map[string]Candidate, invalid map[string]string, grace time.Duration, now time.Time) (*Collectable, *Retained) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, &Retained{Path: path, Reason: err.Error()}
	}
	if !info.Mode().IsRegular() {
		return nil, &Retained{Path: path, Reason: "not a regular file"}
	}
	if reason, bad := invalid[path]; bad {
		return nil, &Retained{Path: path, Reason: reason, Invalid: true}
	}
	staging := strings.HasSuffix(path, producer.PreparedSuffix)
	window := grace
	if staging {
		window = StagingGrace
	}
	candidate, known := verified[path]
	keep := func(reason string) *Retained {
		return &Retained{Path: path, Reason: reason, Root: root, Name: candidate.Name, Identity: candidate.Identity, Size: info.Size()}
	}
	if before == nil || !unchanged(before, info) {
		before = info
	}
	age, basis := ageOf(before, now)
	if age < window {
		kept := keep(fmt.Sprintf("%s is %s old, within the %s grace", basis, units.FormatDuration(age), units.FormatDuration(window)))
		kept.Age, kept.Basis = age, basis
		return nil, kept
	}
	if !staging && !known {
		return nil, &Retained{Path: path, Reason: "not a store entry"}
	}

	lock, err := image.AcquireLock(path, true)
	if err != nil {
		return nil, keep(err.Error())
	}
	lock.Close() //nolint:errcheck

	return &Collectable{
		Path: path, Root: root, Name: candidate.Name, Identity: candidate.Identity,
		Size: info.Size(), Age: age, Basis: basis, Staging: staging,
	}, nil
}

// reread verifies one store entry from its file, and returns why it could not or
// "". The scan may have answered from the artifact cache, which is no ground for
// a deletion.
func reread(path, root string) string {
	parsed, err := ParseFilename(filepath.Base(path))
	if err != nil {
		return err.Error()
	}
	var report Report
	report.verify(path, root, LayoutStored, parsed.Name, parsed.Prefix, readArtifact, nil)
	if len(report.Issues) != 0 {
		return report.Issues[0].Error
	}
	return ""
}

// statStores stats every file in the stores of dirs, by path.
func statStores(dirs []string) map[string]os.FileInfo {
	seen := map[string]os.FileInfo{}
	for _, root := range dirs {
		entries, _ := os.ReadDir(filepath.Join(root, DirName))
		for _, entry := range entries {
			if info, err := entry.Info(); err == nil {
				seen[filepath.Join(root, DirName, entry.Name())] = info
			}
		}
	}
	return seen
}

// unchanged reports whether two stats of a path show one file that was not written, moved or replaced between them.
// Its access time may differ.
func unchanged(a, b os.FileInfo) bool {
	sa, okA := a.Sys().(*syscall.Stat_t)
	sb, okB := b.Sys().(*syscall.Stat_t)
	return okA && okB && os.SameFile(a, b) && sa.Mtim == sb.Mtim && sa.Ctim == sb.Ctim
}

// ageOf is how long ago the file last mattered, from the newest of atime, mtime and ctime.
//   - A refreshed atime (a backup, an indexer) only retains an entry.
//   - On a noatime mount the other two answer.
//   - Basis says which decided, so the two cases can be told apart.
func ageOf(info os.FileInfo, now time.Time) (time.Duration, Basis) {
	newest, basis := info.ModTime(), BasisMtime
	if raw, ok := info.Sys().(*syscall.Stat_t); ok {
		if atime := time.Unix(raw.Atim.Sec, raw.Atim.Nsec); atime.After(newest) {
			newest, basis = atime, BasisAtime
		}
		if ctime := time.Unix(raw.Ctim.Sec, raw.Ctim.Nsec); ctime.After(newest) {
			newest, basis = ctime, BasisCtime
		}
	}
	age := now.Sub(newest)
	if age < 0 {
		// A clock skew across an NFS server is not evidence of anything; treat
		// the entry as brand new, which retains it.
		age = 0
	}
	return age, basis
}

// scanByPath indexes the store entries of dirs by absolute path: the verified
// ones, and the reason for each one that is not. One scan answers for every file
// GC walks.
func scanByPath(dirs []string) (map[string]Candidate, map[string]string) {
	report := Scan(ScanOptions{Dirs: dirs, Stored: true})
	verified := make(map[string]Candidate, len(report.Candidates))
	for _, candidate := range report.Candidates {
		verified[candidate.Path] = candidate
	}
	invalid := make(map[string]string, len(report.Issues))
	for _, issue := range report.Issues {
		invalid[issue.Path] = issue.Error
	}
	return verified, invalid
}

// writableRoots is the configured image roots GC may delete from. A read-only
// root is not a candidate, and a root with no store is skipped rather than
// given one.
func writableRoots() []string {
	var out []string
	for _, root := range config.GetImageSearchPaths() {
		if !utils.CanWriteToDir(root) {
			continue
		}
		if !slices.Contains(out, root) {
			out = append(out, root)
		}
	}
	return out
}
