package ext3

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/image/tool"
	"github.com/condatainer/condatainer/internal/toolpath"
)

// UpperDir is the OverlayFS upper layer inside an ext3 overlay image. Everything
// the user has ever written lives beneath it.
const UpperDir = "/upper"

// Entry is one thing found in the overlay's upper layer.
//
// Path is relative to the directory Walk started in. For a walk of upper/ itself
// it is also the path the payload will have once the wrapper is stripped:
// upper/cnt_env/bin/tool becomes cnt_env/bin/tool in the archive and
// /cnt_env/bin/tool at mount.
type Entry struct {
	Path  string
	Inode string
	Mode  uint32 // as debugfs reports it: 0100644, 040755, 020000, 0120777
	Size  int64
}

// IsDir reports a directory.
func (e Entry) IsDir() bool { return e.Mode&0o170000 == 0o040000 }

// IsCharDev reports a character device. A char device 0:0 in an overlay upper
// layer is a whiteout — the record that a file present in the base was deleted.
func (e Entry) IsCharDev() bool { return e.Mode&0o170000 == 0o020000 }

// Name is the entry's final component.
func (e Entry) Name() string { return path.Base(e.Path) }

// Dir is the entry's parent, relative to the directory Walk started in, or "" at the top level.
func (e Entry) Dir() string {
	d := path.Dir(e.Path)
	if d == "." || d == "/" {
		return ""
	}
	return d
}

// Walk lists everything under upper/<dir> in the image, without mounting it. An empty dir is upper/ itself.
//   - debugfs has no recursive listing, so this walks level by level, batching one session per level.
//   - A directory is listed by inode, so a name with a space or other odd character needs no quoting.
//   - A start that is not in the image yields no entries. An image that cannot be read is ErrUnreadable.
//   - Reading never writes, which is what lets enumeration run against an image whose write bit has not been cleared.
func Walk(ctx context.Context, imgPath, dir string) ([]Entry, error) {
	debugfsPath, err := toolpath.Resolve("debugfs")
	if err != nil {
		return nil, err
	}
	start, found, err := statInode(ctx, debugfsPath, imgPath, path.Join(UpperDir, dir))
	if err != nil || !found {
		return nil, err
	}

	var out []Entry
	level := []listing{{inode: start}}

	for len(level) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entries, err := listDirs(ctx, debugfsPath, imgPath, level)
		if err != nil {
			return nil, err
		}
		var next []listing
		for _, e := range entries {
			out = append(out, e)
			if e.IsDir() {
				next = append(next, listing{inode: e.Inode, path: e.Path})
			}
		}
		level = next
	}
	return out, nil
}

// listing is one directory to list: its inode, and its path relative to where the walk started.
type listing struct {
	inode string
	path  string
}

var inodeLine = regexp.MustCompile(`Inode:\s+(\d+)`)

// ErrUnreadable marks a file that debugfs cannot open as an ext3 filesystem.
var ErrUnreadable = errors.New("cannot be read as an ext3 overlay")

// pathMissing is what debugfs prints for a path that is not in the image.
const pathMissing = "File not found by ext2_lookup"

// openFailed is the line debugfs prints for an image it cannot open, with the reason in front.
var openFailed = regexp.MustCompile(`(?m)^debugfs: (.+) while trying to open `)

// debugfsProblem is the error in what debugfs wrote to stderr, or nil. debugfs exits with 0 also when a command fails.
//   - A path that is not in the image is no problem.
func debugfsProblem(imgPath, stderr string) error {
	if m := openFailed.FindStringSubmatch(stderr); m != nil {
		return fmt.Errorf("%s %w: %s", path.Base(imgPath), ErrUnreadable, m[1])
	}
	for line := range strings.Lines(stderr) {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "debugfs 1.") && !strings.Contains(line, pathMissing) {
			return fmt.Errorf("%s: %s", path.Base(imgPath), line)
		}
	}
	return nil
}

// statInode returns the inode number of p inside the image, and false when p is not there.
func statInode(ctx context.Context, debugfsPath, imgPath, p string) (string, bool, error) {
	cmd := exec.CommandContext(ctx, debugfsPath, "-R", `stat "`+p+`"`, imgPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", false, ctx.Err()
	}
	if err != nil {
		return "", false, &tool.Error{Op: "read overlay", Path: imgPath, Tool: "debugfs", Output: stderr.String(), BaseErr: err}
	}
	m := inodeLine.FindSubmatch(out)
	if m == nil {
		return "", false, debugfsProblem(imgPath, stderr.String())
	}
	return string(m[1]), true, nil
}

// listDirs runs one debugfs session listing every directory in dirs.
func listDirs(ctx context.Context, debugfsPath, imgPath string, dirs []listing) ([]Entry, error) {
	var script bytes.Buffer
	for _, d := range dirs {
		fmt.Fprintf(&script, "ls -p <%s>\n", d.inode)
	}
	script.WriteString("quit\n")

	cmd := exec.CommandContext(ctx, debugfsPath, imgPath)
	cmd.Stdin = &script
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, &tool.Error{
			Op: "list overlay", Path: imgPath, Tool: "debugfs",
			Output: stderr.String(), BaseErr: err,
		}
	}
	return parseListing(stdout.String(), dirs)
}

// debugfsPrompt precedes every command debugfs echoes, and so separates one
// directory's entries from the next.
const debugfsPrompt = "debugfs:"

// parseListing reads batched `ls -p` output and attributes each block to the directory asked for in that position.
//   - The echoed command is counted, never parsed for its path. debugfs redraws a long command through readline and truncates it under TERM=dumb.
//   - Order is reliable: one prompt per command.
func parseListing(out string, dirs []listing) ([]Entry, error) {
	var entries []Entry
	idx := -1
	scanner := bufio.NewScanner(strings.NewReader(out))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, debugfsPrompt) {
			idx++
			continue
		}
		if idx < 0 || idx >= len(dirs) {
			continue
		}
		e, ok := parseEntry(strings.TrimSpace(line), dirs[idx].path)
		if !ok {
			continue
		}
		entries = append(entries, e)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	// Fewer blocks than commands means the output cannot be attributed, and
	// guessing would silently misplace every entry after the gap.
	if idx < len(dirs) {
		return nil, fmt.Errorf("debugfs listed %d of %d directories; its output cannot be attributed", idx+1, len(dirs))
	}
	return entries, nil
}

func parseEntry(line, dir string) (Entry, bool) {
	if !strings.HasPrefix(line, "/") {
		return Entry{}, false
	}
	// A leading empty field, then inode/mode/uid/gid/name/size and a trailing one.
	f := strings.Split(line, "/")
	if len(f) < 7 {
		return Entry{}, false
	}
	name := f[5]
	if name == "" || name == "." || name == ".." {
		return Entry{}, false
	}
	mode, err := strconv.ParseUint(f[2], 8, 32)
	if err != nil {
		return Entry{}, false
	}
	size, _ := strconv.ParseInt(f[6], 10, 64)
	return Entry{Path: path.Join(dir, name), Inode: f[1], Mode: uint32(mode), Size: size}, true
}
