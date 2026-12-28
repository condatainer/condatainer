package server

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/condatainer/condatainer/internal/utils"
)

// fsErrorResponse writes err for path as a human-readable message with a fitting status.
func fsErrorResponse(w http.ResponseWriter, path string, err error) {
	text, status := fsErrorText(path, err)
	http.Error(w, text, status)
}

// fsErrorText is the message for err on path and its status: 403 permission, 404 missing, 400 otherwise.
func fsErrorText(path string, err error) (text string, status int) {
	switch {
	case os.IsPermission(err):
		return "no permission to access " + path, http.StatusForbidden
	case os.IsNotExist(err):
		return path + " does not exist", http.StatusNotFound
	case errors.Is(err, syscall.ENOTDIR):
		return path + " is not a directory", http.StatusBadRequest
	}
	return err.Error(), http.StatusBadRequest
}

// badFileName is the answer to a new name that is a path.
const badFileName = "a name cannot contain / and cannot be . or .."

// isFileName reports whether name is a bare file name.
func isFileName(name string) bool {
	return name != "" && name == filepath.Base(name) && name != "." && name != ".." && name != "/"
}

// maxFSEntries is the maximum number of directory entries returned per request.
// Prevents loading thousands of entries from large shared dirs like /home or /scratch.
const maxFSEntries = 2000

// handleFS serves GET /api/fs?path= — directory listing for the file
// browser — DELETE /api/fs?path= — deleting a file or directory (see
// handleFSDelete in api_files_delete.go) — PATCH /api/fs?path= —
// renaming or moving a file or directory (see handleFSRename in
// api_files_move.go) — and POST /api/fs?path= — creating a folder (see
// handleFSMkdir in api_files_mkdir.go). A listing without path= is of the home.
// Sets X-FS-Path to the listed directory, percent-encoded, and X-FS-Truncated: true
// when the directory exceeds maxFSEntries entries.
func (s *srv) handleFS(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodDelete:
		s.handleFSDelete(w, r)
		return
	case http.MethodPatch:
		s.handleFSRename(w, r)
		return
	case http.MethodPost:
		s.handleFSMkdir(w, r)
		return
	}

	path := r.URL.Query().Get("path")
	if path == "" {
		if home, err := utils.RealHome(); err == nil {
			path = home
		} else {
			path = "/"
		}
	}

	entries, err := os.ReadDir(path)
	if err != nil {
		fsErrorResponse(w, path, err)
		return
	}
	w.Header().Set("X-FS-Path", url.PathEscape(filepath.Clean(path)))

	if len(entries) > maxFSEntries {
		entries = entries[:maxFSEntries]
		w.Header().Set("X-FS-Truncated", "true")
	}

	type fsEntry struct {
		Name       string    `json:"name"`
		IsDir      bool      `json:"is_dir"`
		Path       string    `json:"path"`
		Size       int64     `json:"size,omitempty"`
		ModifiedAt time.Time `json:"modified_at,omitempty"`
		Mode       string    `json:"mode,omitempty"`  // symbolic permissions, e.g. "drwxr-x---"
		Owner      string    `json:"owner,omitempty"` // owner name, or the numeric uid when it has no name
		Group      string    `json:"group,omitempty"` // group name, or the numeric gid when it has no name
	}
	ids := &idNames{users: map[string]string{}, groups: map[string]string{}}
	fill := func(fe *fsEntry, info fs.FileInfo) {
		fe.Size = info.Size()
		fe.ModifiedAt = info.ModTime()
		fe.Mode = lsMode(info.Mode())
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			fe.Owner = ids.user(st.Uid)
			fe.Group = ids.group(st.Gid)
		}
	}
	// Each entry needs a stat for size/mtime (and a follow for symlinks) —
	// on a network filesystem those are per-entry round trips, so they run
	// concurrently; done serially, a full listing takes many seconds.
	out := make([]fsEntry, len(entries))
	sem := make(chan struct{}, 64)
	var wg sync.WaitGroup
	for i, e := range entries {
		out[i] = fsEntry{
			Name:  e.Name(),
			IsDir: e.IsDir(),
			Path:  filepath.Join(path, e.Name()),
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(fe *fsEntry, e os.DirEntry) {
			defer wg.Done()
			defer func() { <-sem }()
			// For symlinks, follow the link to determine if the target is a directory.
			if e.Type()&os.ModeSymlink != 0 {
				if info, err := os.Stat(fe.Path); err == nil {
					fe.IsDir = info.IsDir()
					fill(fe, info)
				}
			} else if info, err := e.Info(); err == nil {
				fill(fe, info)
			}
		}(&out[i], e)
	}
	wg.Wait()
	writeJSON(w, out)
}

// idNames resolves uids and gids to names and caches the result for the
// listing. Lookups run without the lock, so slow ones overlap. An id without
// a name stays numeric.
type idNames struct {
	mu     sync.Mutex
	users  map[string]string
	groups map[string]string
}

func (n *idNames) user(uid uint32) string {
	return n.resolve(n.users, uid, func(id string) (string, error) {
		if u, err := user.LookupId(id); err == nil {
			return u.Username, nil
		}
		return getentName("passwd", id)
	})
}

func (n *idNames) group(gid uint32) string {
	return n.resolve(n.groups, gid, func(id string) (string, error) {
		if g, err := user.LookupGroupId(id); err == nil {
			return g.Name, nil
		}
		return getentName("group", id)
	})
}

// getentName asks the host's name service (LDAP, sssd) for the name of id in
// database db ("passwd" or "group"). The static binary reads only the local
// files itself.
func getentName(db, id string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "getent", db, id).Output()
	if err != nil {
		return "", err
	}
	name, _, _ := strings.Cut(string(out), ":")
	return name, nil
}

func (n *idNames) resolve(cache map[string]string, id uint32, lookup func(string) (string, error)) string {
	key := strconv.FormatUint(uint64(id), 10)
	n.mu.Lock()
	name, ok := cache[key]
	n.mu.Unlock()
	if ok {
		return name
	}
	name, err := lookup(key)
	if err != nil || name == "" {
		name = key
	}
	n.mu.Lock()
	cache[key] = name
	n.mu.Unlock()
	return name
}

// lsMode formats m as ls -l does: a type character and three rwx triples.
//   - setuid and setgid show as s (S without the execute bit) in the user and group triples.
//   - sticky shows as t (T without the execute bit) in the other triple.
func lsMode(m fs.FileMode) string {
	b := []byte("----------")
	switch {
	case m&fs.ModeDir != 0:
		b[0] = 'd'
	case m&fs.ModeSymlink != 0:
		b[0] = 'l'
	case m&fs.ModeNamedPipe != 0:
		b[0] = 'p'
	case m&fs.ModeSocket != 0:
		b[0] = 's'
	case m&fs.ModeCharDevice != 0:
		b[0] = 'c'
	case m&fs.ModeDevice != 0:
		b[0] = 'b'
	}
	for i, c := range "rwxrwxrwx" {
		if m.Perm()&(1<<(8-i)) != 0 {
			b[i+1] = byte(c)
		}
	}
	special := func(i int, on bool, set, unset byte) {
		if !on {
			return
		}
		if b[i] == 'x' {
			b[i] = set
		} else {
			b[i] = unset
		}
	}
	special(3, m&fs.ModeSetuid != 0, 's', 'S')
	special(6, m&fs.ModeSetgid != 0, 's', 'S')
	special(9, m&fs.ModeSticky != 0, 't', 'T')
	return string(b)
}
