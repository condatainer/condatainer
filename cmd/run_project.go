package cmd

import (
	"context"
	"math"
	"path/filepath"

	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/runtime/runscript"
)

// projectContext is a resolved project run: what to mount, and where the job
// must run. Nil when the command was not run from a project root.
type projectContext struct {
	Root string
	// Overlays are absolute paths, in the order the #DEP: lines are written.
	Overlays []string
	// Placed is the same files with the line of each #DEP:, so slots can be placed among them.
	Placed []mount.Placed
}

// projectRunContext resolves a script's declarations through its project lock, or reports that there is no project to resolve against.
//   - list prints the resolved overlays. A run that is about to submit a job leaves it to the job, whose log keeps it.
//   - A script the project ignores resolves as outside the project: nothing is pinned.
//   - The project is the nearest ancestor of the current directory holding cnt-lock/.
//   - The script may live anywhere: declarations resolve against the project root.
//   - The working directory is left to the script and the scheduler.
//   - A #DEP: with no pin resolves live, as outside a project.
func projectRunContext(ctx context.Context, contentScript string, header runscript.Header, list bool) (*projectContext, error) {
	standing, err := standingProjectHere()
	if err != nil || standing == nil {
		return nil, err
	}
	script, err := filepath.Abs(contentScript)
	if err != nil {
		return nil, err
	}
	outside, err := outsideProject(standing.Root, script)
	if err != nil {
		return nil, err
	}
	if outside {
		announceUnlocked(standing.Root, header)
		return nil, nil
	}
	announceProject(standing.Root)

	scanned, err := lock.ScanScript(standing.Root, script)
	if err != nil {
		return nil, err
	}
	resolution, err := standing.ResolveComplete(ctx, scanned.Mounted(),
		project.ResolveOptions{LiveResolve: true, Distro: projectDefaultDistro(), Uncached: true})
	if err != nil {
		return nil, err
	}

	projectRun := &projectContext{Root: standing.Root}
	projectRun.Placed = placeDeclared(header, resolution.Mounts)
	projectRun.Overlays = mount.InHeaderOrder(projectRun.Placed)
	if list {
		printMounts(resolution.Mounts, true)
	}
	return projectRun, nil
}

// placeDeclared puts the mounts of a project run back in the order the script writes its #DEP: lines.
//   - The lock resolves each declaration once and sorts them by key, so the written order is found again through each line's key.
//   - A line a mount answers twice is placed once. A mount no line names keeps its place after the written ones.
func placeDeclared(header runscript.Header, mounts []project.Mount) []mount.Placed {
	byKey := make(map[string]string, len(mounts))
	for _, m := range mounts {
		byKey[m.Request] = m.Path
	}
	var placed []mount.Placed
	used := map[string]bool{}
	for _, d := range header.Deps {
		request, reason := lock.ParseDeclaration(d.String())
		if path, ok := byKey[request.Key]; reason == "" && ok && !used[request.Key] {
			placed = append(placed, mount.Placed{Line: d.Line, Path: path})
			used[request.Key] = true
		}
	}
	for _, m := range mounts {
		if !used[m.Request] {
			placed = append(placed, mount.Placed{Line: math.MaxInt, Path: m.Path})
		}
	}
	return placed
}

// projectCoversScript reports whether a run of the script resolves through the standing project, with nothing printed.
func projectCoversScript(script string) bool {
	standing, err := standingProjectHere()
	if err != nil || standing == nil {
		return false
	}
	abs, err := filepath.Abs(script)
	if err != nil {
		return false
	}
	outside, err := outsideProject(standing.Root, abs)
	return err == nil && !outside
}

// outsideProject reports whether the project's lock does not cover a script.
//   - The project's rules can skip it, or a symlink on its path can lead outside the project or to a file the rules skip.
//   - A symlink to a script of the project is covered, since the scan reads that script under its own name.
func outsideProject(root, script string) (bool, error) {
	member, err := lock.IsMember(root, script)
	if err != nil || !member {
		return !member && err == nil, err
	}
	realScript, err := filepath.EvalSymlinks(script)
	if err != nil {
		return false, nil
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false, nil
	}
	if rel, err := filepath.Rel(root, script); err == nil && realScript == filepath.Join(realRoot, rel) {
		return false, nil
	}
	member, err = lock.IsMember(realRoot, realScript)
	return !member || err != nil, nil
}

// announceUnlocked prints the project line for a script the lock does not cover, marked, when the script declares anything to resolve.
func announceUnlocked(root string, header runscript.Header) {
	if len(header.Deps) > 0 {
		announceProjectMarked(root, "script not locked")
	}
}
