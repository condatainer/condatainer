package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	artifactcache "github.com/condatainer/condatainer/internal/artifact/cache"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/utils"
)

// ErrNotStored reports an artifact that resolved to a flat install rather than
// a store entry.
var ErrNotStored = errors.New("overlay is not a store entry")

// ErrFolderReadOnly reports an overlay that cannot be deleted because its folder cannot be written.
var ErrFolderReadOnly = errors.New("its folder is not writable")

// Entry is one store entry an address names.
type Entry struct {
	Candidate
	// Invalid is why the entry could not be verified, or "". Such an entry is
	// found by its filename, and carries no identity or equivalence key.
	Invalid string
}

// FindEntry returns the nearest store entry an address names.
//   - Each build of the name is read from its file, never from the artifact cache, since the answer decides a deletion.
//   - A verified entry is matched first, then one that cannot be verified, by the name and prefix in its filename.
//   - A build installed only under its plain name is ErrNotStored.
func FindEntry(name string, q IdentityQuery, dirs []string) (Entry, error) {
	stored := Scan(ScanOptions{Dirs: dirs, Name: name, Stored: true, Uncached: true})
	candidate, err := ResolveIdentityIn(name, q, stored)
	if err == nil {
		return Entry{Candidate: candidate}, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return Entry{}, err
	}
	entry, found, invalidErr := invalidEntry(name, q, stored)
	if found || invalidErr != nil {
		return entry, invalidErr
	}
	flat := Scan(ScanOptions{Dirs: dirs, Name: name, Flat: true})
	if candidate, flatErr := ResolveIdentityIn(name, q, flat); flatErr == nil {
		return Entry{}, fmt.Errorf("%w: %s@%s holds the plain name; use `condatainer remove`",
			ErrNotStored, candidate.Name, candidate.Identity.SHA256[:min(len(candidate.Identity.SHA256), DefaultPrefixChars)])
	}
	return Entry{}, err
}

// invalidEntry finds the nearest unverified entry whose filename matches the
// address. Filenames with different prefixes are ambiguous.
func invalidEntry(name string, q IdentityQuery, scanned Report) (Entry, bool, error) {
	var entry Entry
	prefix := ""
	for _, issue := range scanned.Issues {
		parsed, err := ParseFilename(filepath.Base(issue.Path))
		if err != nil || parsed.Name != module.Normalize(name) || !q.matchesPrefix(parsed.Prefix) {
			continue
		}
		info, err := os.Lstat(issue.Path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if prefix != "" {
			if parsed.Prefix != prefix {
				return Entry{}, false, fmt.Errorf("%w: %s@%s matches several entries", ErrAmbiguous, parsed.Name, queryString(q))
			}
			continue
		}
		prefix = parsed.Prefix
		entry = Entry{Invalid: issue.Error, Candidate: Candidate{
			Name: parsed.Name, Path: issue.Path, Root: filepath.Dir(filepath.Dir(issue.Path)),
			Layout: LayoutStored, Size: info.Size(),
		}}
	}
	return entry, prefix != "", nil
}

// matchesPrefix reports whether q can name the entry whose filename has prefix.
// Either may be the longer one.
func (q IdentityQuery) matchesPrefix(prefix string) bool {
	return strings.HasPrefix(prefix, q.SHA256) || strings.HasPrefix(q.SHA256, prefix)
}

// Remove deletes the entry, lock and protection permitting.
//   - ErrInUse: a container is running.
//   - ErrProtected: the identity was pinned by clearing its write bit.
//   - ErrFolderReadOnly: the folder does not let this user delete.
func (e Entry) Remove() error { return removeLocked(e.Path) }

// CheckRemovable reports the error Remove would return. Nothing is deleted.
func (e Entry) CheckRemovable() error { return checkRemovable(e.Path) }

// checkRemovable checks the folder, then takes and releases the file's exclusive lock.
func checkRemovable(path string) error {
	lock, err := lockForRemoval(path)
	if err != nil {
		return err
	}
	return lock.Close()
}

func lockForRemoval(path string) (*image.Lock, error) {
	if !utils.CanWriteToDir(filepath.Dir(path)) {
		return nil, ErrFolderReadOnly
	}
	return image.AcquireLock(path, true)
}

// removeLocked unlinks one artifact under its exclusive inode lock and forgets it from the artifact cache.
//   - The lock is released after the unlink and before the cache update.
//   - That is the only order that cannot leave a cached record for a live file.
func removeLocked(path string) error {
	lock, err := lockForRemoval(path)
	if err != nil {
		return err
	}
	removeErr := os.Remove(path)
	lock.Close() //nolint:errcheck
	if removeErr != nil && !os.IsNotExist(removeErr) {
		return removeErr
	}
	artifactcache.Forget(path)
	return nil
}
