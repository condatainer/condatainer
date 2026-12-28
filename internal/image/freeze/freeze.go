// Package freeze converts a writable ext3 overlay into an immutable SquashFS
// artifact, and back.
//
// Everything here reads the image as a filesystem, never as a mounted overlay.
// What a process sees inside a container is the union of the base and the
// overlay, so packing from there would pack the base; the delta exists in exactly
// one place, the image's own upper/ directory, and reading it needs no inference
// and no comparison.
package freeze

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image/ext3"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/toolpath"
	"github.com/condatainer/condatainer/internal/utils"
)

// Errors a caller distinguishes.
var (
	// ErrEmptyOverlay reports an overlay nobody has written to.
	ErrEmptyOverlay = errors.New("overlay has no payload to freeze")
	// ErrSidecarPath reports an overlay whose .env sets PATH, which a frozen overlay could only record and never apply.
	ErrSidecarPath = errors.New("PATH cannot be set, since CondaTainer builds it")
)

// Options is one freeze.
type Options struct {
	// Image is the writable overlay to freeze. It is read, never written.
	Image string
	// Target is the artifact to write.
	Target string
	// Description is optional prose for `inspect`. Nil takes the #DESC: of the
	// image's .env, else the one of Snapshot, and empty records none.
	Description *string
	// Base is the base .sqf an opaque translation resolves its directories
	// against. Empty skips that translation.
	Base string
	// CompressArgs, BlockSize, Processors and MemMB tune the pack.
	CompressArgs string
	BlockSize    string
	Processors   int
	MemMB        int
	// Snapshot is the frozen environment the image continues from. Set, the
	// artifact is the image layered over it, so it holds both and is
	// self-contained.
	Snapshot string
}

// Result is what a freeze produced.
type Result struct {
	// Path is the artifact.
	Path string
	// Identity is what the artifact was keyed as, hashed from the packed payload.
	// It is also embedded in Manifest, which is why the pack runs in two phases.
	Identity meta.KeyRef
	// Manifest is what was embedded.
	Manifest meta.Manifest
	// Translation is what the deletions became.
	Translation Translation
}

// Freeze packs a writable overlay into an immutable artifact.
//
// It does not rebuild, re-solve or relocate: the payload keeps the paths it has,
// because a conda prefix is full of absolute ones.
func Freeze(ctx context.Context, opts Options) (_ Result, err error) {
	log := logging.FromContext(ctx)

	if _, err := os.Stat(opts.Image); err != nil {
		return Result{}, err
	}

	// A writable overlay keeps its environment in a sidecar, because it is mutable
	// working state. A frozen one cannot: an installed image is immutable and its
	// metadata travels inside it, and the mount path ignores a sidecar beside a
	// .sqf for exactly that reason. So the variables move into the artifact here,
	// or they are lost at the freeze and lost for good.
	sidecar, err := container.ReadEnvSidecarStrict(opts.Image)
	if err != nil {
		return Result{}, err
	}
	env := sidecar.Vars
	if slices.ContainsFunc(env, func(v meta.EnvVar) bool { return v.Key == "PATH" }) {
		return Result{}, fmt.Errorf("%s.env: %w", opts.Image, ErrSidecarPath)
	}
	if opts.Description == nil && sidecar.Description != "" {
		opts.Description = &sidecar.Description
	}
	// The artifact replaces the snapshot beneath the .img, so it records what that one records too.
	if opts.Snapshot != "" {
		rt, err := meta.ReadRuntime(opts.Snapshot)
		if err != nil {
			return Result{}, fmt.Errorf("read the metadata of %s: %w", opts.Snapshot, err)
		}
		for _, name := range sidecar.Unset {
			if !slices.ContainsFunc(rt.Env, func(v meta.EnvVar) bool { return v.Key == name }) {
				log.Warn(fmt.Sprintf("%s.env unsets %s, which the snapshot does not set", filepath.Base(opts.Image), name))
			}
		}
		env = stackEnv(rt.Env, env, sidecar.Unset)
		if opts.Description == nil {
			opts.Description = &rt.Description
		}
	}
	if opts.Snapshot == "" {
		for _, name := range sidecar.Unset {
			log.Warn(fmt.Sprintf("%s.env unsets %s, but the overlay has no snapshot beneath it", filepath.Base(opts.Image), name))
		}
	}

	// The scan reads every inode in the image and resolves opaque directories
	// against the base, which on a real environment is seconds of silence before
	// the pack's own progress starts.
	if opts.Snapshot != "" {
		log.Info(fmt.Sprintf("Packing %s together with %s", filepath.Base(opts.Image), filepath.Base(opts.Snapshot)))
	} else {
		log.Info("Packing " + filepath.Base(opts.Image))
	}
	entries, err := ext3.Walk(ctx, opts.Image, "")
	if err != nil {
		return Result{}, err
	}
	// An .img with nothing in it still freezes over a snapshot when its .env changes the variables or the description.
	if len(entries) == 0 && !(opts.Snapshot != "" && (len(sidecar.Vars)+len(sidecar.Unset) > 0 || sidecar.Description != "")) {
		return Result{}, fmt.Errorf("%w: %s", ErrEmptyOverlay, opts.Image)
	}

	tr, err := Translate(ctx, opts.Image, entries, BaseDirLister(opts.Base))
	if err != nil {
		return Result{}, err
	}
	if tr.Deletions() > 0 {
		log.Debug("Translating deletions", "count", tr.Deletions(), "convention", string(tr.Convention))
	}

	roots := archiveSources(entries, tr)
	if len(roots) == 0 && opts.Snapshot == "" {
		return Result{}, fmt.Errorf("%w: %s", ErrEmptyOverlay, opts.Image)
	}

	if len(env) > 0 {
		log.Debug("Carrying environment", "variables", len(env))
	}

	scratch, err := config.EnsureTmpDir()
	if err != nil {
		return Result{}, fmt.Errorf("stage metadata: %w", err)
	}
	metaDir, err := os.MkdirTemp(scratch, "cnt-freeze-meta-")
	if err != nil {
		return Result{}, fmt.Errorf("stage metadata: %w", err)
	}
	defer os.RemoveAll(metaDir)

	packOpts := PackOptions{
		Image: opts.Image, Target: opts.Target,
		CompressArgs: opts.CompressArgs,
		BlockSize:    opts.BlockSize, Processors: opts.Processors, MemMB: opts.MemMB,
		Snapshot: opts.Snapshot,
	}

	// The payload is packed first, on its own — before the manifest is built, so
	// it can carry what Pack resolved to do it. Its identity is hashed from the
	// finished archive, and only then can the manifest carrying that identity be
	// written and appended — a manifest cannot describe the archive it is inside.
	packTools, err := Pack(ctx, packOpts, entries, tr)
	if err != nil {
		return Result{}, err
	}

	tools := buildTools(ctx)
	tools.Mksquashfs = packTools.Mksquashfs
	tools.Fuse2fs = packTools.Fuse2fs
	tools.FuseOverlayfs = packTools.FuseOverlayfs

	// Pack has written opts.Target, and an archive without its metadata must not stay.
	defer func() {
		if err != nil {
			os.Remove(opts.Target)
		}
	}()

	facts := payloadFacts{MB: payloadSizeMB(entries), Entries: len(entries), Whiteouts: tr.Deletions(), Roots: roots}
	if opts.Snapshot != "" {
		if facts, err = archiveFacts(ctx, opts.Target); err != nil {
			return Result{}, err
		}
	}
	m, rt := describe(opts, tr, env, facts, tools)
	if err := meta.ValidateManifest(m); err != nil {
		return Result{}, err
	}
	if err := meta.ValidateRuntime(rt); err != nil {
		return Result{}, err
	}

	log.Debug("Identifying the packed payload", "target", opts.Target)
	m.Keys.Identity, err = TreeIdentity(ctx, opts.Target)
	if err != nil {
		return Result{}, err
	}
	// Equivalence is the same value. A snapshot has no inputs to abstract away,
	// so "can this substitute" and "is this the same" are one question here.
	m.Keys.Equiv = m.Keys.Identity
	if err := meta.ValidateManifest(m); err != nil {
		return Result{}, err
	}

	staged := filepath.Join(metaDir, meta.DirName)
	if err := os.MkdirAll(staged, 0o755); err != nil {
		return Result{}, fmt.Errorf("stage metadata: %w", err)
	}
	if err := meta.StageManifest(staged, m); err != nil {
		return Result{}, err
	}
	if err := meta.StageRuntime(staged, rt); err != nil {
		return Result{}, err
	}
	packOpts.MetaDir = staged
	if err := AppendMeta(ctx, packOpts); err != nil {
		return Result{}, err
	}
	// In a shared folder a teammate's freeze replaces this file only if they can write it.
	utils.ShareWithParentGroup(opts.Target)
	return Result{Path: opts.Target, Identity: m.Keys.Identity, Manifest: m, Translation: tr}, nil
}

// stackEnv merges a snapshot's variables with those of the .env over it, as a mount of the two does.
//   - The .env's value wins. The snapshot's note stays where the .env has none.
//   - A variable the .env unsets is left out of the snapshot's.
//   - A PATH the snapshot records is left out, since it never applied.
func stackEnv(snapshot, sidecar []meta.EnvVar, unset []string) []meta.EnvVar {
	index := func(vars []meta.EnvVar, key string) int {
		return slices.IndexFunc(vars, func(v meta.EnvVar) bool { return v.Key == key })
	}
	var out []meta.EnvVar
	for _, v := range snapshot {
		if v.Key != "PATH" && index(sidecar, v.Key) < 0 && !slices.Contains(unset, v.Key) {
			out = append(out, v)
		}
	}
	for _, v := range sidecar {
		if i := index(snapshot, v.Key); i >= 0 && v.Note == "" {
			v.Note = snapshot[i].Note
		}
		out = append(out, v)
	}
	return out
}

// describe builds the manifest and runtime a frozen environment embeds. It
// carries no keys: identity is the digest of the file this manifest is inside, so
// it is recorded by whoever refers to the artifact.
func describe(opts Options, tr Translation, env []meta.EnvVar, facts payloadFacts, tools meta.BuildTools) (meta.Manifest, meta.Runtime) {
	platform := meta.NativePlatform()
	description := ""
	if opts.Description != nil {
		description = *opts.Description
	}

	m := meta.Manifest{
		SchemaVersion: meta.SchemaVersion,
		Name:          meta.EnvName,
		Type:          artifact.TypeEnv,
		BuildType:     meta.BuildTypeSnapshot,
		Description:   description,
		Platform:      platform,
		Build: meta.Build{
			Tools:   tools,
			Created: time.Now().UTC(),
		},
		Snapshot: &meta.Snapshot{
			Convention: string(tr.Convention),
			Whiteouts:  facts.Whiteouts,
			PayloadMB:  facts.MB,
			Entries:    facts.Entries,
		},
	}

	rt := meta.Runtime{
		SchemaVersion: meta.SchemaVersion,
		Name:          meta.EnvName,
		Type:          artifact.TypeEnv,
		Description:   description,
		Platform:      platform,
		// {prefix} is kept intact, as it is for every other artifact: the token
		// is substituted when the image is loaded.
		Env: env,
	}
	// The prefix is recorded only when the payload actually has one, since an
	// environment that is all apt packages and no conda prefix would otherwise
	// claim a path it does not provide.
	for _, r := range facts.Roots {
		if "/"+r == meta.EnvPrefix {
			rt.Prefix = meta.EnvPrefix
			break
		}
	}
	return m, rt
}

// payloadSizeMB is what the payload needs as a filesystem: every entry occupies
// at least a block, and a regular file occupies as many as its size rounds up to.
func payloadSizeMB(entries []ext3.Entry) int {
	const block = 4096
	var used int64
	for _, e := range entries {
		if e.Size > block {
			used += (e.Size + block - 1) / block * block
			continue
		}
		used += block
	}
	return int(used/(1024*1024)) + 1
}

// BaseDirLister lists directories inside the base image in one pass.
//   - An opaque directory has no pseudo-file form, so it becomes one whiteout per entry the base holds there.
//   - base is a plain .sqf read directly with unsquashfs, not mounted.
func BaseDirLister(base string) BaseLister {
	return func(ctx context.Context, dirs []string) (map[string][]string, error) {
		out := map[string][]string{}
		if base == "" || len(dirs) == 0 {
			return out, nil
		}

		bin, err := toolpath.Resolve("unsquashfs")
		if err != nil {
			return nil, err
		}

		scratch, err := config.EnsureTmpDir()
		if err != nil {
			return nil, fmt.Errorf("list base directories: %w", err)
		}
		list, err := os.CreateTemp(scratch, "cnt-freeze-dirs-")
		if err != nil {
			return nil, fmt.Errorf("list base directories: %w", err)
		}
		defer os.Remove(list.Name())
		_, writeErr := list.WriteString(strings.Join(dirs, "\n"))
		closeErr := list.Close()
		if writeErr != nil || closeErr != nil {
			return nil, fmt.Errorf("list base directories: %w", errors.Join(writeErr, closeErr))
		}

		args := []string{"-l", "-d", "", "-no-progress", "-extract-file", list.Name(), base}
		cmd := exec.CommandContext(ctx, bin, args...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("list base directories: %w: %s", err, stderr.String())
		}

		// unsquashfs -l lists every entry under a requested directory
		// recursively; grouping each line by its immediate parent recovers "the
		// direct children of X" for every directory the output mentions at all,
		// including ones nobody asked for — harmless extra data. A directory the
		// base does not have produces nothing, the same answer as one that
		// exists and is empty: neither hides anything.
		for _, line := range strings.Split(stdout.String(), "\n") {
			if !strings.HasPrefix(line, "/") {
				continue
			}
			parent := path.Dir(line)
			out[parent] = append(out[parent], path.Base(line))
		}
		for _, dir := range dirs {
			if _, ok := out[dir]; !ok {
				out[dir] = nil
			}
		}
		for dir := range out {
			sort.Strings(out[dir])
		}
		return out, nil
	}
}
