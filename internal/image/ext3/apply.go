package ext3

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/image/tool"
	"github.com/condatainer/condatainer/internal/toolpath"
)

// The marks of a deletion in an upper layer, next to a char device 0:0.
const (
	WhiteoutPrefix = ".wh."           // .wh.<name> deletes <name>
	OpaqueMarker   = ".wh..wh..opq"   // in a directory that hides the one below it
	OpaqueXattr    = "overlay.opaque" // the same, as the end of an attribute name of trusted.* and user.*
)

// Apply copies files of the image's upper layer onto the tree in dest, which then holds what a mount over that tree shows.
//   - want says which directories are entered and which files are copied, by their path under upper/.
//   - What the image deletes or hides is removed from dest, in every directory that is entered.
func Apply(ctx context.Context, imgPath, dest string, want func(p string, dir bool) bool) error {
	entries, err := walk(ctx, imgPath, "", func(e Entry) bool { return want(e.Path, true) })
	if err != nil {
		return err
	}
	// A root keeps every change inside dest, whatever links the tree holds.
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck

	var dirs, files []Entry
	for _, e := range entries {
		hidden := ""
		switch name := e.Name(); {
		case e.IsCharDev():
			hidden = e.Path
		case name == OpaqueMarker:
			hidden = e.Dir()
		case strings.HasPrefix(name, WhiteoutPrefix):
			hidden = path.Join(e.Dir(), strings.TrimPrefix(name, WhiteoutPrefix))
		case e.IsDir():
			if want(e.Path, true) {
				dirs = append(dirs, e)
			}
		default:
			hidden = e.Path // the image's own entry takes the place of the one below it
			if e.Mode&0o170000 == 0o100000 && want(e.Path, false) {
				files = append(files, e)
			}
		}
		if hidden != "" {
			if err := root.RemoveAll(hidden); err != nil {
				return err
			}
		}
	}
	opaque, err := WithXattr(ctx, imgPath, dirs, OpaqueXattr)
	if err != nil {
		return err
	}
	for _, dir := range opaque {
		if err := root.RemoveAll(dir.Path); err != nil {
			return err
		}
	}
	for _, dir := range dirs {
		if err := root.MkdirAll(dir.Path, 0o700); err != nil {
			return err
		}
	}
	return copyFiles(ctx, imgPath, root, files)
}

// copyFiles writes files of the image into root, all of them in one debugfs session.
func copyFiles(ctx context.Context, imgPath string, root *os.Root, files []Entry) error {
	if len(files) == 0 {
		return nil
	}
	debugfsPath, err := toolpath.Resolve("debugfs")
	if err != nil {
		return err
	}
	imgPath, err = filepath.Abs(imgPath)
	if err != nil {
		return err
	}
	// Each file goes out under a number, so no name needs quoting.
	out, err := os.MkdirTemp(root.Name(), ".apply-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(out) //nolint:errcheck

	var script, stderr bytes.Buffer
	for i, e := range files {
		fmt.Fprintf(&script, "dump <%s> %d\n", e.Inode, i)
	}
	cmd := exec.CommandContext(ctx, debugfsPath, imgPath)
	cmd.Dir = out
	cmd.Stdin = &script
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return &tool.Error{Op: "read", Path: imgPath, Tool: "debugfs", Output: stderr.String(), BaseErr: err}
	}
	if err := debugfsProblem(imgPath, stderr.String()); err != nil {
		return err
	}
	for i, e := range files {
		data, err := os.ReadFile(filepath.Join(out, strconv.Itoa(i)))
		if err != nil {
			return fmt.Errorf("%s %w: %s", path.Base(imgPath), ErrDamaged, e.Path)
		}
		if err := root.WriteFile(e.Path, data, 0o600); err != nil {
			return err
		}
	}
	return nil
}
