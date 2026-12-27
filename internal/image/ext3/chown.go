package ext3

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/image/tool"
	"github.com/condatainer/condatainer/internal/toolpath"
)

// ChownRecursively sets the UID and GID of everything at the paths inside an unmounted overlay image, and returns how many files and folders that is.
//   - A path is as seen in the container: "/" is the whole overlay.
//   - A path that is not in the overlay is refused before anything is changed.
//   - The overlay's own folders get the owner too, so the overlay stays writable for it.
func ChownRecursively(ctx context.Context, imagePath string, uid, gid int, paths ...string) (int, error) {
	debugfsPath, err := toolpath.Resolve("debugfs")
	if err != nil {
		return 0, err
	}
	absPath, err := filepath.Abs(imagePath)
	if err != nil {
		return 0, fmt.Errorf("failed to resolve path %s: %w", imagePath, err)
	}

	inodes := map[string]bool{}
	for _, p := range paths {
		found, err := scanInodes(ctx, debugfsPath, absPath, p)
		if err != nil {
			return 0, err
		}
		if len(found) == 0 {
			return 0, fmt.Errorf("%s is not in %s", p, filepath.Base(absPath))
		}
		for _, inode := range found {
			inodes[inode] = true
		}
	}

	var script strings.Builder
	set := func(target string) {
		fmt.Fprintf(&script, "sif %s uid %d\nsif %s gid %d\n", target, uid, target, gid)
	}
	for _, p := range []string{UpperDir, "/work", "/work/work"} {
		set(p)
	}
	for inode := range inodes {
		set("<" + inode + ">")
	}
	if err := Edit(ctx, absPath, "change the owner in", script.String()); err != nil {
		return 0, err
	}
	return len(inodes), nil
}

// Edit runs debugfs commands that change an unmounted image. op says what they do, for the error.
//   - debugfs exits with 0 also when a command fails, so what it prints decides.
func Edit(ctx context.Context, imagePath, op, script string) error {
	debugfsPath, err := toolpath.Resolve("debugfs")
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, debugfsPath, "-w", imagePath)
	cmd.Stdin = strings.NewReader(script + "quit\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err = cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		err = debugfsProblem(imagePath, stderr.String())
	}
	if err != nil {
		return &tool.Error{Op: op, Path: imagePath, Tool: "debugfs", Output: stderr.String(), BaseErr: err}
	}
	return nil
}

// scanInodes returns the inode of the directory at internalPath and of everything beneath it.
// A path that is not in the overlay has none.
func scanInodes(ctx context.Context, debugfsPath, imgPath, internalPath string) ([]string, error) {
	start, found, err := statInode(ctx, debugfsPath, imgPath, filepath.Join(UpperDir, internalPath))
	if err != nil || !found {
		return nil, err
	}
	entries, err := Walk(ctx, imgPath, internalPath)
	if err != nil {
		return nil, err
	}
	inodes := []string{start}
	for _, e := range entries {
		inodes = append(inodes, e.Inode)
	}
	return inodes, nil
}
