package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/artifact/compare"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/image/producer"
)

// storeEntry writes a file into root's store/.
//
// It does not backdate. os.Chtimes moves atime and mtime but sets ctime to now,
// and ctime cannot be written from userspace at all, so a file on a real
// filesystem can never be made to look old to a rule that takes the newest of
// the three. Tests move the clock forward instead, which is what GCOptions.now
// is for.
func storeEntry(t *testing.T, root, filename string, size int) string {
	t.Helper()
	dir := filepath.Join(root, DirName)
	if err := os.MkdirAll(dir, 0o775); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, filename)
	if err := os.WriteFile(path, make([]byte, size), 0o664); err != nil {
		t.Fatal(err)
	}
	return path
}

// later is a clock far enough ahead that everything written now reads as old.
func later() time.Time { return time.Now().Add(90 * 24 * time.Hour) }

// collected indexes a report's collectable entries by path.
func collected(report *GCReport) map[string]Collectable {
	out := map[string]Collectable{}
	for _, entry := range report.Collectable {
		out[entry.Path] = entry
	}
	return out
}

// retained indexes a report's retained entries by path.
func retained(report *GCReport) map[string]string {
	out := map[string]string{}
	for _, entry := range report.Retained {
		out[entry.Path] = entry.Reason
	}
	return out
}

// An entry that cannot be verified is a repair job, not garbage, so it is kept
// for that reason whatever its age.
func TestGCKeepsAnInvalidEntryAtAnyAge(t *testing.T) {
	root := t.TempDir()
	path := storeEntry(t, root, "star--2.7@aaaaaaaaaaaa.sqf", 1024)

	for _, now := range []time.Time{time.Now(), later()} {
		report, err := GC(GCOptions{Dirs: []string{root}, now: now})
		if err != nil {
			t.Fatal(err)
		}
		if len(report.Collectable) != 0 || len(report.Retained) != 1 {
			t.Fatalf("report = %+v, want one retained", report)
		}
		if kept := report.Retained[0]; kept.Path != path || !kept.Invalid || kept.Reason == "" {
			t.Errorf("retained = %+v, want it marked invalid with a reason", kept)
		}
	}
}

// Nothing inside the grace is collectable, whatever else is true of it.
func TestGCKeepsAnEntryInsideTheGrace(t *testing.T) {
	root := t.TempDir()
	f := newFixture(t)
	path := f.stored(root, "star/2.7", idA)
	f.scan(t)

	report, err := GC(GCOptions{Dirs: []string{root}, Grace: 30 * 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if reason := retained(report)[path]; !strings.Contains(reason, "grace") {
		t.Errorf("retained for %q, want the grace reason", reason)
	}
	if kept := report.Retained[0]; kept.Name != "star/2.7" || kept.Identity.SHA256 != idA || kept.Root != root || kept.Size == 0 || kept.Basis == "" {
		t.Errorf("retained = %+v, want the entry described", kept)
	}
}

// An abandoned .part is crash debris rather than an artifact, so it is reported
// without having to validate and on its own short fixed window.
func TestGCReportsAbandonedStagingWithoutValidating(t *testing.T) {
	root := t.TempDir()
	path := storeEntry(t, root, "star--2.7@abc.sqf.slurm-1"+producer.PreparedSuffix, 2048)

	report, err := GC(GCOptions{Dirs: []string{root}, Grace: 365 * 24 * time.Hour, now: later()})
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := collected(report)[path]
	if !ok {
		t.Fatalf("staging file not reported: %+v", report)
	}
	if !entry.Staging {
		t.Error("staging file was not marked as such")
	}
	if report.Reclaimable != 2048 {
		t.Errorf("reclaimable = %d, want the staging file's size", report.Reclaimable)
	}
}

// A young .part may still be being written by a live producer.
func TestGCKeepsRecentStaging(t *testing.T) {
	root := t.TempDir()
	path := storeEntry(t, root, "star--2.7@abc.sqf.local-1"+producer.PreparedSuffix, 2048)

	report, err := GC(GCOptions{Dirs: []string{root}, Grace: 0})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := collected(report)[path]; ok {
		t.Error("a staging file younger than the fixed window was reported collectable")
	}
}

// A container reading an entry holds a shared lock, and the reason has to say
// so rather than blaming age or validity.
func TestGCKeepsAnEntryInUse(t *testing.T) {
	root := t.TempDir()
	path := storeEntry(t, root, "star--2.7@abc.sqf.local-1"+producer.PreparedSuffix, 1024)
	lock, err := image.AcquireLock(path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close() //nolint:errcheck

	report, err := GC(GCOptions{Dirs: []string{root}, now: later()})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := collected(report)[path]; ok {
		t.Fatal("an entry under a shared lock was reported collectable")
	}
	if reason := retained(report)[path]; !strings.Contains(reason, "in use") {
		t.Errorf("retained for %q, want the in-use reason", reason)
	}
}

// Clearing the write bit is how an identity is pinned, and it survives GC.
func TestGCKeepsAProtectedEntry(t *testing.T) {
	root := t.TempDir()
	path := storeEntry(t, root, "star--2.7@abc.sqf.local-1"+producer.PreparedSuffix, 1024)
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o664) }) //nolint:errcheck

	report, err := GC(GCOptions{Dirs: []string{root}, now: later()})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := collected(report)[path]; ok {
		t.Fatal("a write-protected entry was reported collectable")
	}
	if reason := retained(report)[path]; !strings.Contains(reason, "protected") {
		t.Errorf("retained for %q, want the protection reason", reason)
	}
}

// Reporting is the default, so a plain run must leave everything on disk.
func TestGCReportsWithoutDeleting(t *testing.T) {
	root := t.TempDir()
	path := storeEntry(t, root, "star--2.7@abc.sqf.local-1"+producer.PreparedSuffix, 4096)

	report, err := GC(GCOptions{Dirs: []string{root}, now: later()})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Collectable) != 1 || report.Applied {
		t.Fatalf("report = %+v, want one collectable and no apply", report)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("a report deleted something: %v", err)
	}
}

func TestGCApplyDeletesAndReportsWhatItFreed(t *testing.T) {
	root := t.TempDir()
	path := storeEntry(t, root, "star--2.7@abc.sqf.local-1"+producer.PreparedSuffix, 4096)

	report, err := GC(GCOptions{Dirs: []string{root}, Apply: true, now: later()})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Collectable) != 1 || !report.Collectable[0].Removed {
		t.Fatalf("report = %+v, want one removed entry", report)
	}
	if report.Reclaimable != 4096 {
		t.Errorf("reclaimable = %d, want 4096", report.Reclaimable)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("entry survived --apply: %v", err)
	}
}

// An entry that a deletion was to take and could not is marked, with the reason and what it is.
func TestGCMarksAFailedDeletion(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the mode of a folder")
	}
	root := t.TempDir()
	path := storeEntry(t, root, "star--2.7@abc.sqf.local-1"+producer.PreparedSuffix, 64)
	report, err := GC(GCOptions{Dirs: []string{root}, now: later()})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o755) //nolint:errcheck
	report, err = GC(GCOptions{Dirs: []string{root}, Apply: true, After: report})
	if err != nil || len(report.Collectable) != 0 || len(report.Retained) != 1 {
		t.Fatalf("report = %+v, %v, want the entry kept", report, err)
	}
	if kept := report.Retained[0]; !kept.Failed || kept.Root != root || kept.Reason != "cannot be deleted: permission denied" {
		t.Errorf("kept = %+v", kept)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	// An entry the report did not list is kept without being a failure.
	storeEntry(t, root, "star--2.7@def.sqf.local-1"+producer.PreparedSuffix, 64)
	report, err = GC(GCOptions{Dirs: []string{root}, Apply: true})
	if err != nil || len(report.Retained) != 2 || report.Retained[0].Failed || report.Retained[1].Failed {
		t.Errorf("report = %+v, %v, want two kept for their age", report, err)
	}
}

// Deleting across every writable tier by omission is the one thing --apply may
// not do, and it is refused before anything is opened.
func TestGCApplyRefusesAnUnscopedRun(t *testing.T) {
	report, err := GC(GCOptions{Apply: true})
	if !errors.Is(err, ErrUnscoped) {
		t.Fatalf("err = %v, want ErrUnscoped", err)
	}
	if report != nil {
		t.Errorf("report = %+v, want none", report)
	}
}

// Largest first, because the point of the report is deciding what is worth
// reclaiming.
func TestGCSortsBySizeDescending(t *testing.T) {
	root := t.TempDir()
	storeEntry(t, root, "small@a.sqf.local-1"+producer.PreparedSuffix, 1024)
	storeEntry(t, root, "large@b.sqf.local-1"+producer.PreparedSuffix, 8192)

	report, err := GC(GCOptions{Dirs: []string{root}, now: later()})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Collectable) != 2 {
		t.Fatalf("collectable = %+v, want two", report.Collectable)
	}
	if report.Collectable[0].Size < report.Collectable[1].Size {
		t.Errorf("sorted ascending: %d then %d", report.Collectable[0].Size, report.Collectable[1].Size)
	}
}

// Only builds and their partial files are entries. A lock or a stray file is not listed, at any age.
func TestGCListsOnlyEntries(t *testing.T) {
	root := t.TempDir()
	storeEntry(t, root, "notes.txt", 8)
	storeEntry(t, root, "star.sqsh", 8)
	storeEntry(t, root, "star--2.7@aaaaaaaaaaaa.sqf"+filepath.Ext(producer.Path("x")), 8)
	broken := storeEntry(t, root, "star.sqf", 8)
	for _, now := range []time.Time{time.Now(), later()} {
		report, err := GC(GCOptions{Dirs: []string{root}, now: now})
		if err != nil {
			t.Fatal(err)
		}
		if len(report.Collectable) != 0 || len(report.Retained) != 1 || report.Retained[0].Path != broken {
			t.Errorf("report = %+v, want only the .sqf", report)
		}
	}
}

// A root with no store/ is skipped, not given one.
func TestGCCreatesNoStore(t *testing.T) {
	root := t.TempDir()
	if _, err := GC(GCOptions{Dirs: []string{root}, now: later()}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, DirName)); !os.IsNotExist(err) {
		t.Errorf("gc created a store directory: %v", err)
	}
}

// timestamped writes a file with the given atime and mtime.
//
// ctime is always now and cannot be set from userspace, so it is the timestamp
// the other two have to beat — which is why the cases below put atime or mtime
// in the *future* rather than backdating. That is not contrived: it is the only
// way to drive the rule on a real filesystem, and it is exactly what a
// spuriously refreshed atime looks like.
func timestamped(t *testing.T, atime, mtime time.Time) os.FileInfo {
	t.Helper()
	path := filepath.Join(t.TempDir(), "entry.sqf")
	if err := os.WriteFile(path, []byte("payload"), 0o664); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, atime, mtime); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// atime is the signal that tracks use, so when it is the newest it decides.
func TestAgeOfPrefersAtimeWhenItIsNewest(t *testing.T) {
	now := time.Now().Add(24 * time.Hour)
	info := timestamped(t, now.Add(-time.Hour), now.Add(-10*time.Hour))

	age, basis := ageOf(info, now)
	if basis != BasisAtime {
		t.Fatalf("basis = %q, want atime", basis)
	}
	if age < 50*time.Minute || age > 70*time.Minute {
		t.Errorf("age = %s, want about an hour", age)
	}
}

func TestAgeOfPrefersMtimeWhenItIsNewest(t *testing.T) {
	now := time.Now().Add(24 * time.Hour)
	info := timestamped(t, now.Add(-10*time.Hour), now.Add(-time.Hour))

	if _, basis := ageOf(info, now); basis != BasisMtime {
		t.Fatalf("basis = %q, want mtime", basis)
	}
}

// The noatime case: atime frozen at creation and mtime older still, so ctime
// answers. That is no worse than reading ctime alone, which is the floor the
// rule is designed to have.
func TestAgeOfFallsBackToCtimeWhenAtimeIsFrozen(t *testing.T) {
	old := time.Now().Add(-90 * 24 * time.Hour)
	info := timestamped(t, old, old)

	age, basis := ageOf(info, time.Now())
	if basis != BasisCtime {
		t.Fatalf("basis = %q, want ctime", basis)
	}
	if age > time.Minute {
		t.Errorf("age = %s, want ctime's own age rather than the backdated stamps", age)
	}
}

// An NFS server whose clock runs ahead is not evidence that a file is from the
// future. Treating it as brand new retains it, which is the safe direction.
func TestAgeOfClampsClockSkewToZero(t *testing.T) {
	now := time.Now()
	info := timestamped(t, now.Add(time.Hour), now.Add(time.Hour))

	if age, _ := ageOf(info, now); age != 0 {
		t.Fatalf("age = %s, want 0 for a timestamp ahead of the clock", age)
	}
}

// Verifying an entry reads it, and that read is not a use: neither the report nor
// the deletion after it keeps the entry for it. A change after the report does.
func TestGCIgnoresItsOwnReads(t *testing.T) {
	old := readArtifact
	defer func() { readArtifact = old }()
	identity, reads := strings.Repeat("a", 64), 0
	readArtifact = func(path string) (compare.Artifact, error) {
		reads++
		if _, err := os.ReadFile(path); err != nil {
			return compare.Artifact{}, err
		}
		return transactionArtifact("star/2.7", identity), nil
	}
	for _, changed := range []bool{false, true} {
		root := t.TempDir()
		path := storeEntry(t, root, "star--2.7@aaaaaaaaaaaa.sqf", 1024)
		opts := GCOptions{Dirs: []string{root}, Grace: 200 * time.Millisecond}
		time.Sleep(300 * time.Millisecond)

		reads = 0
		report, err := GC(opts)
		if err != nil {
			t.Fatal(err)
		}
		if reads != 1 {
			t.Errorf("the report read the entry %d times, want only the scan's", reads)
		}
		if _, ok := collected(report)[path]; !ok {
			t.Fatalf("the report kept the entry: %s", retained(report)[path])
		}
		if changed {
			if err := os.WriteFile(path, make([]byte, 2048), 0o664); err != nil {
				t.Fatal(err)
			}
		}
		opts.Apply, opts.After = true, report
		if report, err = GC(opts); err != nil {
			t.Fatal(err)
		}
		if _, ok := collected(report)[path]; ok == changed {
			t.Errorf("changed=%v: deleted=%v, kept for %q", changed, ok, retained(report)[path])
		}
	}
}

// The safety property the whole rule exists for: a backup or an indexer that
// reads everything makes entries look newer, and newer means kept.
func TestGCRetainsAnEntryWhoseAtimeWasRefreshed(t *testing.T) {
	root := t.TempDir()
	path := storeEntry(t, root, "star--2.7@abc.sqf.local-1"+producer.PreparedSuffix, 1024)
	clock := later()

	if report, err := GC(GCOptions{Dirs: []string{root}, now: clock}); err != nil {
		t.Fatal(err)
	} else if _, ok := collected(report)[path]; !ok {
		t.Fatal("the entry was not collectable before its atime moved")
	}

	// Something read it — a backup, an indexer, a tree walk. A read moves atime
	// and nothing else, which a zero mtime asks os.Chtimes to leave alone.
	if err := os.Chtimes(path, clock.Add(-time.Minute), time.Time{}); err != nil {
		t.Fatal(err)
	}
	report, err := GC(GCOptions{Dirs: []string{root}, now: clock})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := collected(report)[path]; ok {
		t.Fatal("a refreshed atime did not retain the entry")
	}
	if reason := retained(report)[path]; !strings.Contains(reason, "atime") {
		t.Errorf("retained for %q, want atime named as the deciding stamp", reason)
	}
}
