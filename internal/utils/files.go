package utils

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Standard default permissions
// File: u=rw, g=rw, o=r
const PermFile os.FileMode = 0664

// Private file: u=rw only, for a record that may hold secrets. It is never shared with the group.
const PermPrivate os.FileMode = 0600

// Dir:  u=rwx, g=rwx, o=rx (Requires +x to traverse)
const PermDir os.FileMode = 0775

// Exec: u=rwx, g=rwx, o=rx (Executable files with group write access)
const PermExec os.FileMode = 0775

// --- Extension Checks (String-based) ---

// IsImg checks if the path has an ext3 overlay extension (.img, .ext3).
// Note: In Apptainer context, these imply a writable ext3 image.
func IsImg(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".img" || ext == ".ext3"
}

// IsWritableLayer reports whether path is a writable overlay layer: an .img file, or a staging directory holding upper/ and work/.
func IsWritableLayer(path string) bool {
	return IsImg(path) || (DirExists(filepath.Join(path, "upper")) && DirExists(filepath.Join(path, "work")))
}

// IsSqf checks if the path has a SquashFS extension (.sqf, .sqsh, .squashfs).
// These are read-only compressed images.
func IsSqf(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".sqf" || ext == ".sqsh" || ext == ".squashfs"
}

// IsSif checks if the path has a Singularity Image Format extension (.sif).
// This is the native format for Apptainer/Singularity.
func IsSif(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".sif"
}

// SingularityDir is the metadata directory apptainer writes into a container
// root. Its presence is what makes an unpacked directory runnable as one.
const SingularityDir = ".singularity.d"

// BashPath is where bash must exist inside any chosen container root —
// checked wherever one is built, imported, or selected at run time.
const BashPath = "bin/bash"

// IsSandboxDir reports whether path is an unpacked container root: a directory
// carrying apptainer's own metadata directory. A bare directory is not one —
// apptainer would take it and fail on a root with no runscript.
func IsSandboxDir(path string) bool {
	info, err := os.Stat(filepath.Join(path, SingularityDir))
	return err == nil && info.IsDir()
}

// IsOverlay checks if the path is an overlay file (.img, .sqf, .sqsh, .squashfs).
// This is used for CondaTainer overlay detection.
func IsOverlay(path string) bool {
	return IsImg(path) || IsSqf(path)
}

// IsCondaFile reports whether path is a Conda environment input file:
// a YAML environment file (.yaml/.yml) or an explicit/spec text file (.txt,
// e.g. the @EXPLICIT output of `export -e`). All are accepted by
// `micromamba create -f`.
func IsCondaFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".yaml" || ext == ".yml" || ext == ".txt"
}

// --- Filesystem Checks (OS-based) ---

// ResolveWD returns wd, or the process cwd when wd is "". The one place every
// env-overlay lookup resolves its working directory — FindEnvOverlay for a
// writable overlay, helper.FindEnvSnapshot for a paired `.sqf` with none yet —
// so the two can never disagree about where "here" is.
func ResolveWD(wd string) string {
	if wd == "" {
		wd, _ = os.Getwd()
	}
	return wd
}

// FindEnvOverlay returns the environment overlay in wd (see ResolveWD).
//   - The first of env-$USER.img, env-$USER.ext3, env.img and env.ext3 that exists wins, so a user's own file beats the shared one and .img beats .ext3.
//   - An explicit envImg path is returned as is. "" or "env.img" triggers the search.
//   - It returns "" when nothing is found.
func FindEnvOverlay(envImg, wd string) string {
	if envImg != "" && envImg != "env.img" {
		return envImg
	}
	wd = ResolveWD(wd)
	var stems []string
	if user := os.Getenv("USER"); user != "" {
		stems = append(stems, "env-"+user)
	}
	stems = append(stems, "env")
	for _, stem := range stems {
		for _, ext := range []string{".img", ".ext3"} {
			if p := filepath.Join(wd, stem+ext); FileExists(p) {
				return p
			}
		}
	}
	return ""
}

// maxLinks bounds the symlinks FollowLinks follows.
const maxLinks = 40

// FollowLinks follows path through any symlinks, including one whose target does not exist yet.
func FollowLinks(path string) (string, error) {
	start := path
	for range maxLinks {
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return path, nil
		}
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		path = target
	}
	return "", fmt.Errorf("too many symbolic links at %s", start)
}

// FileExists reports whether path is known to be a file and not a directory. It
// is also false when the path cannot be checked, such as in a directory without
// access.
func FileExists(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return !info.IsDir()
}

// ErrFileNotFound reports a path with nothing at it.
var ErrFileNotFound = errors.New("not found")

// CheckPath returns nil when something is at path, else why it cannot be used. The
// error reads on from the path, as in "run.sh not found".
func CheckPath(path string) error {
	_, err := statPath(path)
	return err
}

// WithoutPath is the reason in a file error, for a message that already names the file.
func WithoutPath(err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	return err
}

// CheckFile is CheckPath for a path that must be a file.
func CheckFile(path string) error {
	info, err := statPath(path)
	if err == nil && info.IsDir() {
		return errors.New("is a directory")
	}
	return err
}

// CheckDir is CheckPath for a path that must be a directory.
func CheckDir(path string) error {
	info, err := statPath(path)
	if err == nil && !info.IsDir() {
		return errors.New("is not a directory")
	}
	return err
}

func statPath(path string) (fs.FileInfo, error) {
	info, err := os.Stat(path)
	var pathErr *fs.PathError
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, unix.ENOTDIR):
		return nil, ErrFileNotFound
	case errors.As(err, &pathErr):
		return nil, fmt.Errorf("cannot be read: %w", pathErr.Err)
	case err != nil:
		return nil, fmt.Errorf("cannot be read: %w", err)
	}
	return info, nil
}

// IsTextFile reports whether the file has no NUL byte in its first 8 KiB.
// Overlay images and archives carry NULs in their headers; a script in any text encoding does not.
func IsTextFile(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close() //nolint:errcheck
	buf := make([]byte, 8192)
	n, err := io.ReadFull(f, buf)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return false, err
	}
	return !bytes.Contains(buf[:n], []byte{0}), nil
}

// DirExists checks if a path exists and is a directory.
func DirExists(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.IsDir()
}

// RemoveDirIfEmpty removes dir if it exists and contains no files or subdirectories.
// Silently does nothing if dir is not empty or does not exist.
func RemoveDirIfEmpty(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) > 0 {
		return
	}
	os.Remove(dir)
}

// RemoveAllWritable removes path like os.RemoveAll. Only when that fails for lack of
// permission does it give the owner rwx on every directory below path (a directory
// without owner write cannot lose its entries) and remove again.
func RemoveAllWritable(path string) error {
	err := os.RemoveAll(path)
	if err == nil || !errors.Is(err, fs.ErrPermission) {
		return err
	}
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, walkErr error) error {
		if d == nil || !d.IsDir() {
			return nil
		}
		if info, statErr := d.Info(); statErr == nil && info.Mode().Perm()&0o700 != 0o700 {
			_ = os.Chmod(p, info.Mode().Perm()|0o700)
		}
		return nil
	})
	return os.RemoveAll(path)
}

// CreateFileWritable creates or truncates a file using standard writable file permissions.
func CreateFileWritable(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, PermFile)
	if err == nil {
		ShareWithParentGroup(path)
	}
	return f, withHomeHint(err, path)
}

// CreateFileNew is CreateFileWritable for a file that must not exist yet.
//   - It fails with an error matching os.ErrExist when path exists, so the caller that creates it owns the name.
func CreateFileNew(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, PermFile)
	if err == nil {
		ShareWithParentGroup(path)
	}
	return f, withHomeHint(err, path)
}

// CreateFileEmpty is CreateFileWritable for a file that another program fills in.
//   - mksquashfs keeps the permissions of a file it writes over, and gives one it creates no group write whatever the umask.
func CreateFileEmpty(path string) error {
	f, err := CreateFileWritable(path)
	if err != nil {
		return err
	}
	return f.Close()
}

// ShareWithParentGroup grants the group g+rw (plus g+x on dirs and executables) when
// path's parent is group-writable, and does nothing otherwise — so files land
// group-writable in a shared "2775" install and untouched in a personal one.
// Best-effort: errors are ignored (path may be on another owner's dir).
func ShareWithParentGroup(path string) {
	pi, err := os.Stat(filepath.Dir(path))
	if err != nil || pi.Mode()&0020 == 0 { // parent not group-writable
		return
	}
	fi, err := os.Stat(path)
	if err != nil {
		return
	}
	mode := fi.Mode().Perm()
	if fi.IsDir() {
		mode |= 0070 // g+rwx
	} else {
		mode |= 0060 // g+rw
		if mode&0100 != 0 {
			mode |= 0010 // g+x when u+x (executables)
		}
	}
	_ = os.Chmod(path, mode)
}

// MakeExecutable adds an execute bit wherever the matching read bit is set (x where r),
// then shares with the parent group. Mirroring the read bits keeps it umask-respecting,
// unlike os.Chmod(path, PermExec) which forces 0775 and leaks group/other-write into
// personal installs — so prefer this whenever a created file must be made executable.
func MakeExecutable(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	mode := fi.Mode().Perm()
	if mode&0400 != 0 {
		mode |= 0100 // u+x when u+r
	}
	if mode&0040 != 0 {
		mode |= 0010 // g+x when g+r
	}
	if mode&0004 != 0 {
		mode |= 0001 // o+x when o+r
	}
	if err := os.Chmod(path, mode); err != nil {
		return err
	}
	ShareWithParentGroup(path)
	return nil
}

// MkdirAllShared is os.MkdirAll plus ShareWithParentGroup on every level it creates, so nested dirs under a shared "2775" tree all become group-writable.
//   - Pre-existing dirs are left untouched.
//   - Prefer this over os.MkdirAll for data/state directories.
func MkdirAllShared(dir string) error {
	// Collect the missing levels first, so we only share the ones we create.
	var created []string // deepest first
	for p := filepath.Clean(dir); ; {
		if DirExists(p) {
			break
		}
		created = append(created, p)
		parent := filepath.Dir(p)
		if parent == p { // reached filesystem root
			break
		}
		p = parent
	}
	if err := os.MkdirAll(dir, PermDir); err != nil {
		return withHomeHint(err, dir)
	}
	// Shallowest-first, so each level's parent is already shared when we reach it.
	for i := len(created) - 1; i >= 0; i-- {
		ShareWithParentGroup(created[i])
	}
	return nil
}

// EnsureWritableDir creates dir if it does not exist, then checks it is writable.
//   - Permissions are set only when the directory is newly created.
//   - Returns true if the directory exists (or was created) and is writable.
func EnsureWritableDir(dir string) bool {
	if !DirExists(dir) {
		if err := os.MkdirAll(dir, PermDir); err != nil {
			return false
		}
		ShareWithParentGroup(dir)
	}
	return CanWriteToDir(dir)
}

// CanWriteToDir checks whether an existing directory is writable using a permission check syscall, without creating the directory or writing any files.
//   - Returns false if the directory does not exist.
//   - Use this for probe operations (display, bind decisions, search-path scanning).
//   - Use EnsureWritableDir when you intend to actually create the directory on first use.
func CanWriteToDir(dir string) bool {
	if _, err := os.Stat(dir); err != nil {
		return false
	}
	return unix.Access(dir, unix.W_OK|unix.X_OK) == nil
}

// CanWriteToFile reports whether path can be written to.
//   - An existing file must itself be writable — a writable parent directory is not enough, since a read-only file (e.g. a frozen shared config) cannot be opened for writing.
//   - A file that does not exist yet only needs a writable ancestor directory.
func CanWriteToFile(path string) bool {
	if _, err := os.Stat(path); err == nil {
		return unix.Access(path, unix.W_OK) == nil
	}
	return CanWriteToExistingAncestor(filepath.Dir(path))
}

// CanWriteToExistingAncestor walks up the path until it finds an existing
// directory and checks whether it is writable. Use this when dir may not exist
// yet but will be created by MkdirAll — a non-existent dir is not read-only,
// it just needs a writable parent.
func CanWriteToExistingAncestor(dir string) bool {
	for d := dir; d != filepath.Dir(d); d = filepath.Dir(d) {
		if _, err := os.Stat(d); err == nil {
			return unix.Access(d, unix.W_OK|unix.X_OK) == nil
		}
	}
	return false
}

// --- Gzip JSON Helpers ---

// ReadGzipJSONFile opens a .json.gz file and decodes JSON into out.
func ReadGzipJSONFile(path string, out any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	gzReader, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gzReader.Close()

	return json.NewDecoder(gzReader).Decode(out)
}

// WriteGzipJSONFileAtomic encodes value as JSON, writes it as .json.gz to a temp file,
// then atomically renames it to path.
func WriteGzipJSONFileAtomic(path string, value any) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, PermFile)
	if err != nil {
		return err
	}
	defer os.Remove(tmp) // no-op after successful rename; cleans up on any error path

	gzWriter, err := gzip.NewWriterLevel(f, gzip.BestSpeed)
	if err != nil {
		f.Close()
		return err
	}
	if err := json.NewEncoder(gzWriter).Encode(value); err != nil {
		gzWriter.Close()
		f.Close()
		return err
	}
	if err := gzWriter.Close(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}

	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ShareWithParentGroup(path)
	return nil
}

// ValidateBinary reports whether bin is an executable file, or a name found on PATH.
func ValidateBinary(binPath string) bool {
	if binPath == "" {
		return false
	}

	// If it's a full path, check directly
	if filepath.IsAbs(binPath) {
		info, err := os.Stat(binPath)
		if err != nil {
			return false
		}
		// Check if it's executable (unix-style check)
		return info.Mode()&0111 != 0
	}

	// Otherwise, try to find it in PATH
	_, err := exec.LookPath(binPath)
	return err == nil
}

// WorkingPath is path relative to the working directory when it lies under it, else absolute.
// A file directly in the working directory starts with ./ so it reads as a path, not a name.
func WorkingPath(path string) string {
	wd, err := os.Getwd()
	if err != nil {
		return path
	}
	rel, err := filepath.Rel(wd, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path
	}
	if !strings.Contains(rel, string(filepath.Separator)) {
		return "." + string(filepath.Separator) + rel
	}
	return rel
}
