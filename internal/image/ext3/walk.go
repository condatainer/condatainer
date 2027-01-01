package ext3

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"regexp"
	"slices"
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
//   - A start that is not in the image yields no entries. An image that cannot be read is ErrUnreadable, and one with a damaged directory is ErrDamaged.
//   - Reading never writes, which is what lets enumeration run against an image whose write bit has not been cleared.
func Walk(ctx context.Context, imgPath, dir string) ([]Entry, error) {
	return walk(ctx, imgPath, dir, func(Entry) bool { return true })
}

// walk is Walk that lists only the directories that enter accepts.
func walk(ctx context.Context, imgPath, dir string, enter func(Entry) bool) ([]Entry, error) {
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
			if e.IsDir() && enter(e) {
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

// ErrDamaged marks an image with a folder or file that debugfs cannot read.
var ErrDamaged = errors.New("is damaged, and part of it cannot be read")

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
		return "", false, &tool.Error{Op: "read", Path: imgPath, Tool: "debugfs", Output: stderr.String(), BaseErr: err}
	}
	m := inodeLine.FindSubmatch(out)
	if m == nil {
		return "", false, debugfsProblem(imgPath, stderr.String())
	}
	return string(m[1]), true, nil
}

// listDirs lists every directory in dirs. One that cannot be read is an error, never an empty directory.
func listDirs(ctx context.Context, debugfsPath, imgPath string, dirs []listing) ([]Entry, error) {
	inodes := make([]string, len(dirs))
	for i, d := range dirs {
		inodes[i] = d.inode
	}
	blocks, err := eachInode(ctx, debugfsPath, imgPath, "ls -p", inodes)
	if err != nil {
		return nil, err
	}
	var entries []Entry
	for i, block := range blocks {
		for _, line := range block {
			if e, ok := parseEntry(strings.TrimSpace(line), dirs[i].path); ok {
				entries = append(entries, e)
			}
		}
	}
	return entries, nil
}

// WithXattr returns the entries that have an extended attribute whose name ends in suffix.
//   - It reads the raw filesystem, so it sees the trusted.* names a mount hides from an unprivileged reader.
func WithXattr(ctx context.Context, imgPath string, entries []Entry, suffix string) ([]Entry, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	debugfsPath, err := toolpath.Resolve("debugfs")
	if err != nil {
		return nil, err
	}
	inodes := make([]string, len(entries))
	for i, e := range entries {
		inodes[i] = e.Inode
	}
	blocks, err := eachInode(ctx, debugfsPath, imgPath, "ea_list", inodes)
	if err != nil {
		return nil, err
	}
	var out []Entry
	for i, block := range blocks {
		// An attribute is the line "name (length) = value".
		if slices.ContainsFunc(block, func(line string) bool {
			f := strings.Fields(line)
			return len(f) > 1 && strings.HasSuffix(f[0], suffix)
		}) {
			out = append(out, entries[i])
		}
	}
	return out, nil
}

// eachInode runs a debugfs command on every inode in one session, and returns the lines each one printed.
//   - An inode needs no quoting, unlike a path.
func eachInode(ctx context.Context, debugfsPath, imgPath, command string, inodes []string) ([][]string, error) {
	var script bytes.Buffer
	for _, inode := range inodes {
		fmt.Fprintf(&script, "%s <%s>\n", command, inode)
	}
	script.WriteString("quit\n")

	cmd := exec.CommandContext(ctx, debugfsPath, imgPath)
	cmd.Stdin = &script
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, &tool.Error{
			Op: "read", Path: imgPath, Tool: "debugfs",
			Output: stderr.String(), BaseErr: err,
		}
	}
	if err := debugfsProblem(imgPath, stderr.String()); errors.Is(err, ErrUnreadable) {
		return nil, err
	} else if err != nil {
		said := err.Error()
		reason := said[strings.LastIndex(said, ": ")+2:] // debugfs puts a word of the command in front
		return nil, fmt.Errorf("%s %w: %s", path.Base(imgPath), ErrDamaged, reason)
	}
	return splitBlocks(stdout.String(), len(inodes))
}

// debugfsPrompt precedes every command debugfs echoes, and so separates the output of one command from the next.
const debugfsPrompt = "debugfs:"

// splitBlocks splits the output of a session of n commands into the lines each one printed.
//   - The echoed command is counted, never parsed. debugfs redraws a long command through readline and truncates it under TERM=dumb.
//   - Order is reliable: one prompt per command.
func splitBlocks(out string, n int) ([][]string, error) {
	blocks := make([][]string, n)
	idx := -1
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, debugfsPrompt) {
			idx++
			continue
		}
		if idx >= 0 && idx < n {
			blocks[idx] = append(blocks[idx], strings.TrimRight(line, "\n"))
		}
	}
	// Fewer blocks than commands means the output cannot be attributed, and
	// guessing would silently misplace everything after the gap.
	if idx < n {
		return nil, fmt.Errorf("debugfs answered %d of %d commands; its output cannot be attributed", idx+1, n)
	}
	return blocks, nil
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
