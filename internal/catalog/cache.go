package catalog

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Cache is a directory and a staleness bound supplied by the caller. The layout
// beneath Dir belongs to this package, keyed per source base.
//
// It bounds fetched bytes only. A filesystem source is authoritative and free
// to stat, so nothing local is cached and nothing local can go stale.
type Cache struct {
	Dir string
	TTL time.Duration
}

func (c Cache) enabled() bool { return c.Dir != "" }

// get returns the cached bytes for a source path, and whether they are within
// the TTL. Bytes past the TTL are still returned: a fetch that fails can serve
// them, which is the normal state of a compute node with no route out.
func (c Cache) get(base, path string) (data []byte, fresh bool) {
	if !c.enabled() {
		return nil, false
	}
	name := c.file(base, path)
	info, err := os.Stat(name)
	if err != nil {
		return nil, false
	}
	data, err = os.ReadFile(name)
	if err != nil {
		return nil, false
	}
	return data, time.Since(info.ModTime()) < c.TTL
}

// put writes bytes for a source path, replacing any previous copy in one step
// so a concurrent reader never sees a half-written file. Files are 0600 in 0700
// directories: a private source's recipes are cached here too.
func (c Cache) put(base, path string, data []byte) error {
	if !c.enabled() {
		return nil
	}
	name := c.file(base, path)
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(name), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), name)
}

// remove drops the cached copy of a source path.
func (c Cache) remove(base, path string) {
	if c.enabled() {
		os.Remove(c.file(base, path)) //nolint:errcheck // a copy that stays is only served when offline
	}
}

// Expire marks everything cached for bases as past the TTL, and removes what is cached for any other base.
//   - The next read fetches again, and still has the expired copy to serve when the fetch fails.
func (c Cache) Expire(bases []string) error {
	if !c.enabled() {
		return nil
	}
	dirs, err := os.ReadDir(c.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, base := range bases {
		keep[c.file(base, "")] = true
	}
	for _, d := range dirs {
		dir := filepath.Join(c.Dir, d.Name())
		if !keep[dir] {
			if err := os.RemoveAll(dir); err != nil {
				return err
			}
			continue
		}
		err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			return os.Chtimes(path, time.Unix(0, 0), time.Unix(0, 0))
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// file is where a source path lands: one directory per source base, keyed by a
// digest so two bases cannot collide, with the path kept readable below it.
func (c Cache) file(base, path string) string {
	sum := sha256.Sum256([]byte(base))
	return filepath.Join(c.Dir, hex.EncodeToString(sum[:8]), filepath.FromSlash(path))
}
