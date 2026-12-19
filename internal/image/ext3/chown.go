package ext3

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/image/tool"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/toolpath"
)

// ChownRecursively changes the UID/GID of files inside an unmounted overlay image.
// It maps the provided internalPath (e.g., "/") to the overlay's "/upper" structure.
func ChownRecursively(ctx context.Context, imagePath string, uid, gid int, internalPath string) error {
	debugfsPath, err := toolpath.Resolve("debugfs")
	if err != nil {
		return err
	}

	absPath, err := filepath.Abs(imagePath)
	if err != nil {
		return fmt.Errorf("failed to resolve path %s: %w", imagePath, err)
	}

	targetPath := filepath.Join(UpperDir, internalPath)
	name := filepath.Base(absPath)
	log := logging.FromContext(ctx)

	log.Info(fmt.Sprintf("Scanning %s inside %s (uid=%d gid=%d)",
		targetPath, name, uid, gid))

	inodes, err := scanInodes(ctx, debugfsPath, absPath, internalPath)
	if err != nil {
		return &tool.Error{
			Op:      "scan inodes",
			Path:    absPath,
			Tool:    "debugfs",
			Output:  err.Error(),
			BaseErr: err,
		}
	}

	skeletonInodes := []string{"/upper", "/work", "/work/work"}

	uniqueInodes := make(map[string]bool)
	for _, inode := range inodes {
		uniqueInodes[inode] = true
	}

	if len(uniqueInodes) == 0 {
		log.Debug(fmt.Sprintf("no inodes found to modify at %s", targetPath))
	}

	log.Info(fmt.Sprintf("Updating %d inodes (uid=%d gid=%d) in %s",
		len(uniqueInodes), uid, gid, name))

	var cmds []string

	for _, p := range skeletonInodes {
		cmds = append(cmds, fmt.Sprintf("sif %s uid %d", p, uid))
		cmds = append(cmds, fmt.Sprintf("sif %s gid %d", p, gid))
	}

	for inode := range uniqueInodes {
		cmds = append(cmds, fmt.Sprintf("sif <%s> uid %d", inode, uid))
		cmds = append(cmds, fmt.Sprintf("sif <%s> gid %d", inode, gid))
	}
	cmds = append(cmds, "quit")

	script := strings.Join(cmds, "\n")
	cmd := exec.CommandContext(ctx, debugfsPath, "-w", absPath)
	cmd.Stdin = strings.NewReader(script)

	if out, err := cmd.CombinedOutput(); err != nil {
		return &tool.Error{
			Op:      "chown inodes",
			Path:    absPath,
			Tool:    "debugfs",
			Output:  string(out),
			BaseErr: err,
		}
	}

	log.Info(fmt.Sprintf("Permissions updated for %s", name), "kind", "success")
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
