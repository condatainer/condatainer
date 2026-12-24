package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/runtime/runscript"
	"github.com/condatainer/condatainer/internal/utils"
)

// projectLine is one #DEP: of a script a project run resolves, and the declaration it resolves as.
type projectLine struct {
	Written string
	Key     string
	Line    int
}

// projectContext is a resolved project run: what to mount, and where the job
// must run. Nil when the command was not run from a project root.
type projectContext struct {
	Root string
	// Lines are the script's #DEP: lines, in the order written.
	Lines []projectLine
	// Overlays are absolute paths, in the order the #DEP: lines are written.
	Overlays []string
	// Placed is the same files with the line of each #DEP:, so slots can be placed among them.
	Placed []mount.Placed
	// Mounts is what each declaration resolved to. Unresolved is those that did not, which only a preview keeps.
	Mounts     []project.Mount
	Unresolved []project.Unresolved
	// Snapshot is how the env.sqf under a .img of the #DEP: lines resolves, which only a preview keeps.
	Snapshot *project.Resolution
}

// projectRunContext resolves a script's declarations through its project lock, or reports that there is no project to resolve against.
//   - list prints the resolved overlays. A run that is about to submit a job leaves it to the job, whose log keeps it.
//   - A script the project ignores resolves as outside the project: nothing is pinned.
//   - The project is the nearest ancestor of the current directory holding cnt-lock/.
//   - The script may live anywhere: declarations resolve against the project root.
//   - The working directory is left to the script and the scheduler.
//   - A relative file is looked for beside the script, then in the working directory.
//   - A #DEP: with no pin of its own borrows another pin, or mounts what is here.
//   - A declaration nothing answers is refused, except in a preview, which keeps it to show.
func projectRunContext(ctx context.Context, contentScript string, header runscript.Header, list, preview bool) (*projectContext, error) {
	standing, err := standingProjectHere()
	if err != nil || standing == nil {
		return nil, err
	}
	script, err := filepath.Abs(contentScript)
	if err != nil {
		return nil, err
	}
	outside, err := outsideProject(standing.Root, script, warnUnreadGitignore)
	if err != nil {
		return nil, err
	}
	if outside {
		announceUnlocked(standing.Root, header)
		return nil, nil
	}
	announceProject(standing.Root)

	var lines []projectLine
	var requests []lock.Request
	seen := map[string]bool{}
	for _, d := range header.Deps {
		request, reason := standing.Declare(d.String(), filepath.Dir(script), "")
		if reason != "" {
			return nil, fmt.Errorf("%s: %s", d.String(), reason)
		}
		lines = append(lines, projectLine{Written: d.String(), Key: request.Declaration(), Line: d.Line})
		if !seen[request.Declaration()] {
			seen[request.Declaration()] = true
			requests = append(requests, request)
		}
	}
	resolution, err := project.Resolve(ctx, standing.Root, standing.Lock, requests,
		project.ResolveOptions{LiveResolve: true, Distro: projectDefaultDistro(), Uncached: true})
	if err != nil {
		return nil, err
	}
	if refusal := resolution.Refusal(); refusal != nil && !preview {
		return nil, refusal
	}

	projectRun := &projectContext{Root: standing.Root, Lines: lines, Mounts: resolution.Mounts, Unresolved: resolution.Unresolved}
	projectRun.Placed = placeDeclared(lines, resolution.Mounts)
	projectRun.Overlays = mount.InHeaderOrder(projectRun.Placed)
	if preview {
		if projectRun.Snapshot, err = pairedSnapshot(ctx, projectRun.Overlays); err != nil {
			return nil, err
		}
	}
	if list {
		printMounts(resolution.Mounts, true)
	}
	return projectRun, nil
}

// placeDeclared puts each mount of a project run at the line of its #DEP:.
//   - A line a mount answers twice is placed once, at the first.
func placeDeclared(lines []projectLine, mounts []project.Mount) []mount.Placed {
	byKey := make(map[string]string, len(mounts))
	for _, m := range mounts {
		byKey[m.Declaration()] = m.Path
	}
	var placed []mount.Placed
	for _, l := range lines {
		if path, ok := byKey[l.Key]; ok {
			placed = append(placed, mount.Placed{Line: l.Line, Path: path})
			delete(byKey, l.Key)
		}
	}
	return placed
}

// projectDryDependencies prints the dependencies of a dry run in a project, in the order the script writes them.
//   - A name is written with what it mounts. A file is written as the script names it.
//   - A writable file has nothing to pin, so it is neither marked nor counted.
//   - The env.sqf under a writable file is written before it, by its path in the project.
//   - A line that nothing answers is written with the reason.
func projectDryDependencies(base dryLine, projectRun *projectContext) {
	var lines []dryLine
	pinned, unpinned, missing := 0, 0, 0
	used := map[string]bool{}
	mounts, unresolved := projectRun.Mounts, projectRun.Unresolved
	snapshot := ""
	if s := projectRun.Snapshot; s != nil {
		for _, m := range s.Mounts {
			snapshot = m.Request
		}
		for _, u := range s.Unresolved {
			snapshot = u.Request
		}
		mounts, unresolved = slices.Concat(mounts, s.Mounts), slices.Concat(unresolved, s.Unresolved)
	}
	add := func(written, key string) {
		if used[key] {
			return
		}
		for _, m := range mounts {
			if m.Declaration() != key {
				continue
			}
			used[key] = true
			line := dryLine{ok: true, text: written}
			if utils.IsImg(m.Path) {
				lines = append(lines, line)
				return
			}
			switch {
			case m.Name == "":
				line.text += "  (not pinned)"
			case module.IsPathDep(written):
				if m.Borrowed || m.Live {
					line.text += "  (not pinned)"
				}
			default:
				line.text += " → " + mountTarget(m)
			}
			if m.Unpinned || m.Borrowed || m.Live {
				unpinned++
			} else {
				pinned++
			}
			lines = append(lines, line)
			return
		}
		for _, u := range unresolved {
			if u.Declaration() == key {
				used[key] = true
				missing++
				lines = append(lines, dryLine{text: written, cause: u.Reason})
				return
			}
		}
	}
	for _, l := range projectRun.Lines {
		if snapshot != "" && utils.IsImg(l.Written) {
			add(strings.TrimPrefix(snapshot, lock.PathPrefix), snapshot)
		}
		add(l.Written, l.Key)
	}
	// A problem of the lock itself names no line.
	for _, u := range projectRun.Unresolved {
		add(strings.TrimPrefix(u.Declaration(), lock.PathPrefix), u.Declaration())
	}
	count := fmt.Sprintf("%d pinned, %d not pinned", pinned, unpinned)
	if missing > 0 {
		count += fmt.Sprintf(", %d missing", missing)
	}
	fmt.Printf("Project: %s\n", projectRun.Root)
	writeDryDependencies(count, base, lines)
}

// projectBaseMount is what the standing project's base pin resolves to, when it has one and its overlay is here.
func projectBaseMount(ctx context.Context) (project.Mount, bool) {
	standing, err := standingProjectHere()
	if err != nil || standing == nil {
		return project.Mount{}, false
	}
	if _, ok := standing.Lock.Pins[lock.BaseKey]; !ok {
		return project.Mount{}, false
	}
	resolution, err := standing.ResolveComplete(ctx, []lock.Request{{Key: lock.BaseKey, Kind: lock.KindName}}, project.ResolveOptions{Uncached: true})
	if err != nil || len(resolution.Mounts) != 1 {
		return project.Mount{}, false
	}
	return resolution.Mounts[0], true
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
	outside, err := outsideProject(standing.Root, abs, func(error) {})
	return err == nil && !outside
}

// outsideProject reports whether the project's lock does not cover a script.
//   - The project's rules can skip it, or a symlink on its path can lead outside the project or to a file the rules skip.
//   - A symlink to a script of the project is covered, since the scan reads that script under its own name.
//   - unread is told of a `.gitignore` that cannot be read, which then has no rules.
func outsideProject(root, script string, unread func(error)) (bool, error) {
	member, err := lock.IsMember(root, script, unread)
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
	member, err = lock.IsMember(realRoot, realScript, unread)
	return !member || err != nil, nil
}

// warnUnreadGitignore says that a `.gitignore` cannot be read, for a command that goes on without its rules.
func warnUnreadGitignore(err error) {
	utils.PrintWarning("%v; its rules are not applied", err)
}

// warnOtherProject says when the lock of a project the run does not use covers the script. shown is the script as it was typed.
//   - Nothing is said with --project or --no-project, where the project was chosen.
func warnOtherProject(script, shown string) {
	if projectRootFlag != "" || noProjectRequested {
		return
	}
	abs, err := filepath.Abs(script)
	if err != nil {
		return
	}
	owner, err := lock.RootAbove(filepath.Dir(abs))
	if err != nil {
		return
	}
	standing, err := standingProjectHere()
	if err != nil || standing != nil && sameFile(standing.Root, owner) {
		return
	}
	if outside, err := outsideProject(owner, abs, func(error) {}); err != nil || outside {
		return
	}
	utils.PrintWarning("%s belongs to the project at %s, which is not used from here", shown, owner)
}

// sameFile reports whether two paths reach one file or directory.
func sameFile(a, b string) bool {
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

// announceUnlocked prints the project line for a script the lock does not cover, marked, when the script declares anything to resolve.
func announceUnlocked(root string, header runscript.Header) {
	if len(header.Deps) > 0 {
		announceProjectMarked(root, "script not locked")
	}
}
