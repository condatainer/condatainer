package project

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/utils"
)

// Standing is the project a caller is standing in, loaded once from its
// working directory. Every overlay- and base-resolution entry point in this
// package hangs off it, so `exec`/`run`'s `-o` handling, a helper's `#DEP:`
// names, and root resolution all read one lock the same way
// instead of three packages repeating "find the root, load the lock, handle
// no-project" on their own.
type Standing struct {
	Root string
	Lock *lock.Lock
}

// StandingAtRoot resolves the project rooted exactly at root, or ErrNoProject. Nothing is searched above it.
func StandingAtRoot(root string) (*Standing, error) {
	root, err := lock.RootAt(root)
	if err != nil {
		return nil, err
	}
	current, err := lock.Load(root)
	if err != nil {
		return nil, err
	}
	return &Standing{Root: root, Lock: current}, nil
}

// StandingAt resolves the project rooted at or above cwd — walking up through
// ancestors, so standing anywhere inside a project's tree is recognized, not
// only at its root — or (nil, nil) when no ancestor has one, the caller's cue
// to fall back to its own ordinary resolution unchanged.
func StandingAt(cwd string) (*Standing, error) {
	root, err := lock.RootAbove(cwd)
	if errors.Is(err, lock.ErrNoProject) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	current, err := lock.Load(root)
	if err != nil {
		return nil, err
	}
	return &Standing{Root: root, Lock: current}, nil
}

// ResolveComplete is Resolve against the standing project, refusing when anything is unresolved.
//   - It resolves and never acquires.
//   - Whether an unpinned name may fall back to what is installed is the caller's choice, through opts.LiveResolve.
func (s *Standing) ResolveComplete(ctx context.Context, requests []lock.Request, opts ResolveOptions) (*Resolution, error) {
	resolution, err := Resolve(ctx, s.Root, s.Lock, requests, opts)
	if err != nil {
		return nil, err
	}
	if err := resolution.Refusal(); err != nil {
		return nil, err
	}
	return resolution, nil
}

// DefaultDistro is the distro a bare name expands under: the standing project's
// selected root, else the configured default_distro. A nil Standing, outside any project, answers the configured one.
func (s *Standing) DefaultDistro() string {
	if s != nil {
		if distro := s.SelectedDistro(); distro != "" {
			return distro
		}
	}
	return config.ResolvedDefaultDistro()
}

// ResolveNames resolves each of names — parsed with the same grammar a `#DEP:` uses — the way `exec -o` does: a pinned name through its pin, any other name live against what is installed.
//   - It returns one Mount per name, in order; a name nothing installed answers has an empty Path, for the caller to acquire.
//   - A name is typed, so a relative file is read from cwd, empty for the process's own working directory.
//   - A pinned artifact absent here refuses naming `project restore`, and a file that does not exist refuses.
//   - Candidate keys are read from the images, never from the disk cache.
func (s *Standing) ResolveNames(ctx context.Context, cwd string, names []string) ([]Mount, error) {
	if len(names) == 0 {
		return nil, nil
	}
	requests := make([]lock.Request, len(names))
	for i, name := range names {
		request, reason := s.Declare(name, "", cwd)
		if reason != "" {
			return nil, fmt.Errorf("%s: %s", name, reason)
		}
		requests[i] = request
	}
	resolution, err := Resolve(ctx, s.Root, s.Lock, requests, ResolveOptions{LiveResolve: true, Distro: s.DefaultDistro(), Uncached: true})
	if err != nil {
		return nil, err
	}
	answered := make(map[string]Mount, len(resolution.Mounts))
	for _, mount := range resolution.Mounts {
		answered[mount.Declaration()] = mount
	}
	var refused Resolution
	mounts := make([]Mount, len(requests))
	for i, request := range requests {
		if mount, ok := answered[request.Declaration()]; ok {
			mounts[i] = mount
			continue
		}
		if _, _, pinned := lock.MatchPinFor(s.Lock, resolution.verified, request, s.DefaultDistro()); pinned || request.Kind != lock.KindName {
			refused.Unresolved = append(refused.Unresolved, unresolvedFor(resolution, request))
		}
		mounts[i] = Mount{Request: request.Key, Type: request.Dep.Type}
	}
	if len(refused.Unresolved) > 0 {
		return nil, RefusalOf(s.Root, refused.Unresolved)
	}
	return mounts, nil
}

// Absent returns the lock keys of the pins that are not on this machine and that a restore can supply, sorted: of names, of env and of the root.
//   - names and a .sqf env are read as ResolveNames reads them. For a writable .img env it is the env.sqf under it. env may be "".
//   - What no pin answers is left out.
//   - A pin that is not here and that no restore supplies, such as a changed file, is the error.
//   - Candidate keys are read from the images, never from the disk cache.
func (s *Standing) Absent(ctx context.Context, cwd string, names []string, env string) ([]string, error) {
	var requests []lock.Request
	if _, ok := s.Lock.Pins[lock.BaseKey]; ok {
		requests = append(requests, lock.Request{Key: lock.BaseKey, Kind: lock.KindName})
	}
	switch {
	case utils.IsImg(env):
		if !filepath.IsAbs(env) {
			env = filepath.Join(utils.ResolveWD(cwd), env)
		}
		names = append(slices.Clip(names), container.SnapshotPath(env))
	case utils.IsSqf(env):
		names = append(slices.Clip(names), env)
	}
	for _, name := range names {
		request, reason := s.Declare(name, "", cwd)
		if reason != "" {
			return nil, fmt.Errorf("%s: %s", name, reason)
		}
		requests = append(requests, request)
	}
	resolution, err := Resolve(ctx, s.Root, s.Lock, requests, ResolveOptions{LiveResolve: true, Distro: s.DefaultDistro(), Uncached: true})
	if err != nil {
		return nil, err
	}
	var pins []string
	var absent Resolution
	supplied := true
	for _, unresolved := range resolution.Unresolved {
		if unresolved.Pin == "" {
			continue
		}
		absent.Unresolved = append(absent.Unresolved, unresolved)
		pins = append(pins, unresolved.Pin)
		supplied = supplied && unresolved.Restorable
	}
	if !supplied {
		return nil, RefusalOf(s.Root, absent.Unresolved)
	}
	slices.Sort(pins)
	return slices.Compact(pins), nil
}

// unresolvedFor is the entry of resolution for request, else the one for its pin key, which a problem of the lock is under.
func unresolvedFor(resolution *Resolution, request lock.Request) Unresolved {
	for _, unresolved := range resolution.Unresolved {
		if unresolved.Declaration() == request.Declaration() {
			return unresolved
		}
	}
	for _, unresolved := range resolution.Unresolved {
		if unresolved.Request == request.Key {
			return unresolved
		}
	}
	return Unresolved{Request: request.Key, Type: request.Dep.Type}
}

// Base resolves the standing project's reserved root pin (lock.BaseKey) to a local path.
//   - It returns "" and no error when there is no base pin, so a caller falls through to its own default.
//   - It is strict, unlike ResolveNames: an unresolved pin refuses naming `project restore`, never falling back to the machine's default_distro.
//   - Candidate keys are read from the images, never from the disk cache.
func (s *Standing) Base(ctx context.Context) (string, error) {
	if _, ok := s.Lock.Pins[lock.BaseKey]; !ok {
		return "", nil
	}
	resolution, err := s.ResolveComplete(ctx,
		[]lock.Request{{Key: lock.BaseKey, Kind: lock.KindName}}, ResolveOptions{Uncached: true})
	if err != nil {
		return "", err
	}
	return resolution.Mounts[0].Path, nil
}

// SelectedDistro reports the distro named by the standing project's base pin, or ""
// when there is none or the lookup fails, so a completion or display path falls back
// to the configured default. It reads the vendored manifest only, so it answers in a
// fresh clone that has restored nothing.
func (s *Standing) SelectedDistro() string {
	pin, ok := s.Lock.Pins[lock.BaseKey]
	if !ok {
		return ""
	}
	// set-distro and DeriveBase only ever compose "<distro>/base", so the name
	// has one slash to cut on, and every architecture's artifact has the same one.
	return lock.BaseDistro(s.Root, pin)
}

// RefusalOf is why a project cannot mount the unresolved overlays, or nil when there are none.
//   - Those that are missing are one list, and those that are here and cannot be used are another, each with its reason.
//   - It names `project restore` only when a pinned artifact is absent, which is what restore supplies.
//   - A changed file names `project pin`, which keeps it, and `project restore --replace`.
//   - `project pin` is named only for a file it takes, and `--replace` only for one a restore can bring back.
func RefusalOf(root string, all []Unresolved) error {
	if len(all) == 0 {
		return nil
	}
	var missing, others strings.Builder
	for _, unresolved := range all {
		if !unresolved.Missing {
			fmt.Fprintf(&others, "\n  - %s: %s", unresolved.Shown(), unresolved.Reason)
			continue
		}
		fmt.Fprintf(&missing, "\n  - %s", unresolved.Shown())
		if unresolved.Note != "" {
			fmt.Fprintf(&missing, "  (%s)", unresolved.Note)
		}
		missing.WriteString(unresolved.Unusable)
	}
	var out strings.Builder
	if missing.Len() > 0 {
		fmt.Fprintf(&out, "missing overlays:%s", missing.String())
	}
	if others.Len() > 0 {
		if out.Len() > 0 {
			out.WriteString("\n\n")
		}
		fmt.Fprintf(&out, "overlays that cannot be used:%s", others.String())
	}
	if slices.ContainsFunc(all, func(u Unresolved) bool { return u.Restorable }) {
		fmt.Fprintf(&out, "\n\nrun `condatainer project restore --project %s` to restore the pinned ones", root)
	}
	var pinnable []string
	for _, unresolved := range all {
		if unresolved.Pinnable {
			pinnable = append(pinnable, unresolved.Changed)
		}
	}
	slices.Sort(pinnable)
	if len(pinnable) > 0 {
		out.WriteString("\n\nto keep a changed file, pin it again:")
		for _, file := range slices.Compact(pinnable) {
			fmt.Fprintf(&out, "\n  condatainer project pin --project %s %s%s", root, lock.PathPrefix, file)
		}
	}
	if slices.ContainsFunc(all, func(u Unresolved) bool { return u.Changed != "" && !u.Unrestorable && !u.Obstructed }) {
		lead := "\n\nto bring back the pinned file:"
		if len(pinnable) > 0 {
			lead = "\nor bring back the pinned file:"
		}
		fmt.Fprintf(&out, "%s\n  condatainer project restore --project %s --replace", lead, root)
	}
	return errors.New(out.String())
}
