package squashfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image/tool"
	"github.com/condatainer/condatainer/internal/toolpath"
	"github.com/condatainer/condatainer/internal/utils"
)

// CatFile reads a file out of a SquashFS archive, distinguishing a missing file
// from a missing tool, an unreadable file and a corrupt archive, so a caller can
// tell "predates the manifest format" from "unsquashfs is missing".
//
// offset skips that many bytes, which is how a SquashFS partition inside a SIF
// is read in place; pass 0 for a plain .sqf.
func CatFile(sqfPath, filePath string, offset int64) ([]byte, error) {
	bin, err := unsquashfsBin()
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(sqfPath); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", tool.ErrUnreadable, sqfPath, err)
	}
	inner := strings.TrimPrefix(filePath, "/")

	args := offsetArgs(offset)
	cmd := exec.Command(bin, append(append(args, "-cat", sqfPath), inner)...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err == nil {
		return out, nil
	}
	if cause := classifyStderr(stderr.String(), sqfPath); cause != nil {
		return nil, cause
	}
	if strings.Contains(stderr.String(), "no matches for") {
		return nil, fmt.Errorf("%w: %s in %s", tool.ErrFileNotFound, inner, sqfPath)
	}

	// This unsquashfs may predate -cat (4.5), so extraction decides.
	return catExtractFile(bin, sqfPath, inner, offset)
}

// ReadAll reads every file of a .sqf and discards it, which finds data that cannot be read or unpacked.
//   - A changed byte that still unpacks is not found, since the archive holds no checksums.
//   - Damage is tool.ErrCorrupt.
func ReadAll(ctx context.Context, sqfPath string) error {
	bin, err := unsquashfsBin()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, bin, "-pf", os.DevNull, sqfPath)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err = cmd.Run()
	if err == nil || ctx.Err() != nil {
		return ctx.Err()
	}
	said := strings.TrimSpace(stderr.String())
	switch cause := classifyStderr(said, sqfPath); {
	case errors.Is(cause, tool.ErrCorrupt):
		return utils.Refuse(tool.ErrCorrupt, "%s is damaged: not all of its files can be read", filepath.Base(sqfPath))
	case cause != nil:
		return cause
	}
	return &tool.Error{Op: "read", Path: sqfPath, Tool: "unsquashfs", Output: said, BaseErr: err}
}

// unreadable is the error of an unsquashfs run that failed without saying anything about the archive, as when it cannot start a thread.
func unreadable(sqfPath string, err error, stderr string) error {
	if said := strings.TrimSpace(stderr); said != "" {
		return fmt.Errorf("%w: %s: %s", tool.ErrUnreadable, sqfPath, said)
	}
	return fmt.Errorf("%w: %s: %w", tool.ErrUnreadable, sqfPath, err)
}

// offsetArgs returns the unsquashfs flags that skip a leading byte offset.
func offsetArgs(offset int64) []string {
	if offset <= 0 {
		return nil
	}
	return []string{"-offset", strconv.FormatInt(offset, 10)}
}

// classifyStderr maps unsquashfs diagnostics to a sentinel, or returns nil when
// the failure is not conclusive and the extraction fallback should decide.
func classifyStderr(stderr, sqfPath string) error {
	low := strings.ToLower(stderr)
	switch {
	case strings.Contains(low, "squashfs superblock"),
		strings.Contains(low, "can't find a squashfs"),
		strings.Contains(low, "not a squashfs"),
		strings.Contains(low, "read on filesystem failed"),
		strings.Contains(low, "file system corruption"),
		strings.Contains(low, "failed to read/uncompress"):
		utils.PrintDebug("unsquashfs on %s: %s", sqfPath, strings.TrimSpace(stderr))
		return utils.Refuse(tool.ErrCorrupt, "%s is damaged or not a SquashFS image", filepath.Base(sqfPath))
	case strings.Contains(low, "permission denied"):
		utils.PrintDebug("unsquashfs on %s: %s", sqfPath, strings.TrimSpace(stderr))
		return fmt.Errorf("%w: %s: %w", tool.ErrUnreadable, sqfPath, fs.ErrPermission)
	case strings.Contains(low, "-offset") && strings.Contains(low, "invalid"):
		return fmt.Errorf("%w: unsquashfs has no -offset support (needs squashfs-tools 4.4+)", toolpath.ErrToolMissing)
	}
	return nil
}

// catExtractFile reads a file by extracting it into a temp dir. In-archive symlinks are
// resolved manually, since single-file extraction yields a dangling link while
// -cat follows links itself.
func catExtractFile(bin, sqfPath, filePath string, offset int64) ([]byte, error) {
	scratch, err := config.EnsureTmpDir()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", tool.ErrUnreadable, err)
	}
	tmpDir, err := os.MkdirTemp(scratch, "cnt-sqf-cat-")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", tool.ErrUnreadable, err)
	}
	defer os.RemoveAll(tmpDir) //nolint:errcheck

	base := offsetArgs(offset)
	for hop := 0; hop < 4; hop++ {
		dest := filepath.Join(tmpDir, strconv.Itoa(hop))
		args := append(append([]string{}, base...), "-q", "-n", "-no-xattrs", "-d", dest, sqfPath, filePath)
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "LC_ALL=C")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			if cause := classifyStderr(stderr.String(), sqfPath); cause != nil {
				return nil, cause
			}
			return nil, unreadable(sqfPath, err, stderr.String())
		}
		extracted := filepath.Join(dest, filePath)
		fi, err := os.Lstat(extracted)
		if err != nil {
			// unsquashfs exits 0 when nothing matched, so an absent output path
			// is how a missing entry actually shows up.
			return nil, fmt.Errorf("%w: %s in %s", tool.ErrFileNotFound, filePath, sqfPath)
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			data, err := os.ReadFile(extracted)
			if err != nil {
				return nil, fmt.Errorf("%w: %w", tool.ErrUnreadable, err)
			}
			return data, nil
		}
		target, err := os.Readlink(extracted)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", tool.ErrUnreadable, err)
		}
		if filepath.IsAbs(target) {
			filePath = strings.TrimPrefix(filepath.Clean(target), "/")
		} else {
			filePath = filepath.Clean(filepath.Join(filepath.Dir(filePath), target))
		}
	}
	return nil, fmt.Errorf("%w: %s in %s: too many symlink hops", tool.ErrFileNotFound, filePath, sqfPath)
}

// ExtractDir extracts one directory out of a SquashFS archive into destDir, keeping the archive-relative path.
//   - Extracting ".cnt" into /tmp/x yields /tmp/x/.cnt/…. A missing directory is ErrFileNotFound.
//   - It is one call, not one per file. Every archive read spawns an unsquashfs process.
//   - A caller needing several files from one directory extracts it and reads the copies.
func ExtractDir(sqfPath, dirPath, destDir string, offset int64) error {
	inner := strings.TrimPrefix(dirPath, "/")
	warning, err := extract(sqfPath, destDir, offset, inner)
	if err != nil {
		return err
	}
	// unsquashfs exits 0 when nothing matched, so the output says what was there.
	if _, err := os.Stat(filepath.Join(destDir, inner)); err != nil {
		if warning != nil {
			return warning
		}
		return fmt.Errorf("%w: %s in %s", tool.ErrFileNotFound, dirPath, sqfPath)
	}
	return nil
}

// ExtractFiles extracts what matches any of patterns, shell patterns of paths in the archive, into destDir. A pattern that matches nothing is no error.
func ExtractFiles(sqfPath, destDir string, patterns ...string) error {
	_, err := extract(sqfPath, destDir, 0, patterns...)
	return err
}

// extract runs unsquashfs for patterns. warning is its complaint about something it did extract.
func extract(sqfPath, destDir string, offset int64, patterns ...string) (warning, err error) {
	bin, err := unsquashfsBin()
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(sqfPath); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", tool.ErrUnreadable, sqfPath, err)
	}

	// -no-xattrs because the destination is scratch: an unprivileged user cannot
	// restore security.* attributes, and without this unsquashfs exits non-zero
	// over a file it extracted perfectly well.
	args := append(offsetArgs(offset), "-q", "-n", "-no-xattrs", "-d", destDir, sqfPath)
	cmd := exec.Command(bin, append(args, patterns...)...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if cause := classifyStderr(stderr.String(), sqfPath); cause != nil {
		return nil, cause
	}
	if runErr == nil {
		return nil, nil
	}
	// Exit 2 is a warning about something it did extract. Any other failure may
	// have left part of it out.
	failure := unreadable(sqfPath, runErr, stderr.String())
	var exit *exec.ExitError
	if errors.As(runErr, &exit) && exit.ExitCode() == 2 {
		return failure, nil
	}
	return nil, failure
}
