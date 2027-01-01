package freeze

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image/ext3"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/procgroup"
	execpkg "github.com/condatainer/condatainer/internal/runtime/exec"
	"github.com/condatainer/condatainer/internal/toolpath"
	"github.com/condatainer/condatainer/internal/utils"
)

// PackOptions is one freeze pack.
type PackOptions struct {
	// Image is the source overlay. It is read, never written.
	Image string
	// Target is the .sqf to write.
	Target string
	// MetaDir is the staged .cnt directory. AppendMeta adds it to a finished
	// archive; Pack itself never carries it, because the manifest cannot be
	// written until the payload it identifies has been packed.
	MetaDir string
	// CompressArgs and BlockSize are mksquashfs tuning, as the build spells them.
	CompressArgs string
	BlockSize    string
	Processors   int
	// MemMB caps the cache of mksquashfs. Zero leaves its own default.
	MemMB int
	// Snapshot is the frozen environment the image continues from. Set, the
	// archive is the image layered over it and is self-contained.
	Snapshot string
}

// Pack writes the overlay's upper/ layer to a SquashFS artifact, translating whiteouts.
//   - It returns the tools it resolved, captured where each is resolved.
//   - The payload is read through a fuse2fs mount in an apptainer job, so nothing is copied.
//   - The image is made read-only meanwhile, because fuse2fs decides by permission bits, not -o ro.
//   - The job holds no capability that skips permission checks, so that bit holds in it too.
//   - With Snapshot set the image is packed layered over that snapshot (see packStacked).
func Pack(ctx context.Context, opts PackOptions, entries []ext3.Entry, tr Translation) (meta.BuildTools, error) {
	log := logging.FromContext(ctx)

	mksquashfsBin, err := toolpath.Resolve("mksquashfs")
	if err != nil {
		return meta.BuildTools{}, err
	}
	tools := meta.BuildTools{Mksquashfs: mksquashfsVersion(ctx, mksquashfsBin)}

	img, err := filepath.Abs(opts.Image)
	if err != nil {
		return meta.BuildTools{}, err
	}
	target, err := filepath.Abs(opts.Target)
	if err != nil {
		return meta.BuildTools{}, err
	}

	sources := archiveSources(entries, tr)
	if opts.Snapshot == "" && len(sources) == 0 {
		return meta.BuildTools{}, fmt.Errorf("%s has an empty upper/; there is nothing to freeze", opts.Image)
	}

	// A pack writes four small files and nothing payload-sized: the exclude list,
	// the pseudo-file definitions, and the staged manifest and runtime. They go to
	// the scratch a build uses rather than beside the artifact, which would
	// scatter working directories into an images directory and, on NFS, leave
	// .nfs* placeholders behind.
	scratch, err := config.EnsureTmpDir()
	if err != nil {
		return meta.BuildTools{}, fmt.Errorf("stage translation: %w", err)
	}
	stage, err := os.MkdirTemp(scratch, "cnt-freeze-")
	if err != nil {
		return meta.BuildTools{}, fmt.Errorf("stage translation: %w", err)
	}
	defer os.RemoveAll(stage)

	if opts.Snapshot != "" {
		return packStacked(ctx, opts, img, target, stage, mksquashfsBin, tools, entries, tr)
	}

	fuse2fs, err := findFuse2fs()
	if err != nil {
		return meta.BuildTools{}, err
	}
	tools.Fuse2fs = fuse2fsVersion(ctx, fuse2fs)
	restore, err := protect(img)
	if err != nil {
		return meta.BuildTools{}, err
	}
	defer restore()

	mnt := filepath.Join(stage, "mnt")
	if err := os.MkdirAll(mnt, 0o755); err != nil {
		return meta.BuildTools{}, fmt.Errorf("stage mountpoint: %w", err)
	}
	upper := filepath.Join(mnt, ext3.UpperDir)

	args, err := stageTranslation(stage, tr)
	if err != nil {
		return meta.BuildTools{}, err
	}

	packSources := make([]string, 0, len(sources)+1)
	for _, s := range sources {
		packSources = append(packSources, utils.ShellWord(path.Join(upper, s)))
	}

	script := packScript(packSources, target, args, opts, mksquashfsBin)
	log.Debug("Packing snapshot",
		"source", opts.Image, "target", opts.Target,
		"roots", strings.Join(sources, " "), "deletions", tr.Deletions())

	mount, err := fuse2fsMount(fuse2fs, img, mnt, stage)
	if err != nil {
		return meta.BuildTools{}, err
	}
	if err := utils.CreateFileEmpty(target); err != nil {
		return meta.BuildTools{}, fmt.Errorf("cannot create %s: %w", opts.Target, err)
	}
	err = MountedRun(ctx, []Mount{mount},
		[]string{img, stage, target, mksquashfsBin, fuse2fs}, script, execpkg.IOFromContext(ctx))
	if err != nil {
		os.Remove(target)
		return meta.BuildTools{}, fmt.Errorf("pack %s: %w", opts.Target, err)
	}
	if info, err := os.Stat(target); err != nil || info.Size() == 0 {
		os.Remove(target)
		return meta.BuildTools{}, fmt.Errorf("pack produced no overlay at %s", opts.Target)
	}
	return tools, nil
}

// AppendMeta adds the staged .cnt directory to a finished archive. An archive that already has one is refused.
//   - It is a second mksquashfs run because the manifest records the payload's identity, known only once the payload is packed.
func AppendMeta(ctx context.Context, opts PackOptions) error {
	if opts.MetaDir == "" {
		return fmt.Errorf("no metadata staged to append to %s", opts.Target)
	}
	mksquashfsBin, err := toolpath.Resolve("mksquashfs")
	if err != nil {
		return err
	}
	target, err := filepath.Abs(opts.Target)
	if err != nil {
		return err
	}
	metaDir, err := filepath.Abs(opts.MetaDir)
	if err != nil {
		return err
	}

	// -noappend is deliberately absent: that flag is what makes mksquashfs
	// overwrite, and here the existing archive is the thing being added to.
	//
	// -no-recovery because appending otherwise writes a recovery copy into the
	// process working directory and says so on stdout. It buys nothing here: a
	// failed append deletes the artifact and the freeze is rerun from the
	// overlay, which is still there.
	//
	// metaDir is passed as-is, not bound to a fixed path: mksquashfs names an
	// archive root after its source's basename, and the staged directory is
	// already called .cnt on disk, so no remapping is needed.
	args := []string{
		utils.ShellWord(metaDir), utils.ShellWord(target),
		"-keep-as-directory", "-all-root", "-no-xattrs", "-quiet", "-no-progress", "-no-recovery",
		"-processors", fmt.Sprint(processors(opts.Processors)),
	}
	if opts.MemMB > 0 {
		args = append(args, "-mem", fmt.Sprintf("%dM", opts.MemMB))
	}
	if opts.BlockSize != "" {
		args = append(args, "-b", opts.BlockSize)
	}
	if opts.CompressArgs != "" {
		args = append(args, opts.CompressArgs)
	}

	cmd := exec.CommandContext(ctx, "/bin/bash", "-c",
		fmt.Sprintf("trap 'exit 130' INT TERM\n%s %s\n", utils.ShellWord(mksquashfsBin), strings.Join(args, " ")))
	// Silent unless it fails.
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := procgroup.RunStep(cmd); err != nil {
		if said := strings.TrimSpace(output.String()); said != "" {
			return fmt.Errorf("append metadata to %s: %w: %s", opts.Target, err, said)
		}
		return fmt.Errorf("append metadata to %s: %w", opts.Target, err)
	}
	if collided(output.String()) {
		return fmt.Errorf("append metadata to %s: it already carries /%s", opts.Target, meta.DirName)
	}
	return nil
}

// collided reports whether mksquashfs renamed the source rather than adding it.
//   - mksquashfs adds; it cannot replace a path.
//   - Against a target that already holds /.cnt it keeps the old one and lands the new beside it as .cnt_1, announcing that on stdout and exiting 0 — so the run reads as a success while every reader would take the stale copy.
//   - The announcement is the only signal.
func collided(said string) bool {
	return strings.Contains(said, "already used")
}

// archiveSources are the top-level entries of upper/, which become the archive's
// roots: upper/cnt_env becomes /cnt_env at mount. Excluded markers are dropped
// here as well as in the exclude file, since a source that is itself a marker
// would otherwise be packed under its own name.
func archiveSources(entries []ext3.Entry, tr Translation) []string {
	excluded := map[string]bool{}
	for _, p := range tr.Exclude {
		excluded[p] = true
	}
	var out []string
	for _, e := range entries {
		if e.Dir() != "" || excluded[e.Path] {
			continue
		}
		out = append(out, e.Path)
	}
	sort.Strings(out)
	return out
}

// stageTranslation writes the -ef and -pf files and returns the arguments that
// reference them.
//   - Paths are excluded by pattern, since an exclude without -wildcards must exist and also takes every hard link of the file.
func stageTranslation(stage string, tr Translation) ([]string, error) {
	args := []string{"-wildcards"}
	write := func(name, content, flag string) error {
		if content == "" {
			return nil
		}
		p := filepath.Join(stage, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			return fmt.Errorf("stage %s: %w", name, err)
		}
		args = append(args, flag, p)
		return nil
	}
	if err := write("exclude", tr.ExcludeFile(), "-ef"); err != nil {
		return nil, err
	}
	if err := write("pseudo", tr.PseudoFile(), "-pf"); err != nil {
		return nil, err
	}
	return args, nil
}

// protect clears the source's write bit for the duration of the pack and returns
// a function restoring it. An image that is already read-only is left alone,
// including its permissions afterwards — clearing the write bit is how an
// artifact is pinned, and freeze must not quietly unpin one.
func protect(img string) (func(), error) {
	info, err := os.Stat(img)
	if err != nil {
		return nil, err
	}
	mode := info.Mode().Perm()
	if mode&0o222 == 0 {
		return func() {}, nil
	}
	if err := os.Chmod(img, mode&^0o222); err != nil {
		return nil, fmt.Errorf("protect %s for reading: %w", img, err)
	}
	return func() { _ = os.Chmod(img, mode) }, nil
}

// processors is how many compressor threads the pack may use.
//   - Never zero and never omitted: without -processors mksquashfs takes every core on the machine.
func processors(n int) int {
	if n > 0 {
		return n
	}
	return config.DefaultNcpu
}

// packScript renders the mksquashfs invocation. -no-xattrs for the reason
// build/squashfs.go gives; nothing here needs them, since an opaque directory's
// xattr is re-expressed as whiteouts precisely because it could not be carried.
// -quiet keeps the progress bar, which quiet mode hides with -no-progress.
//   - Each of sources is already a shell word, since one may be an array the script fills. Every other path is quoted here.
func packScript(sources []string, target string, translation []string, opts PackOptions, mksquashfsBin string) string {
	args := []string{
		strings.Join(sources, " "), utils.ShellWord(target),
		"-noappend", "-keep-as-directory", "-all-root", "-no-xattrs", "-quiet",
	}
	if utils.QuietMode {
		args = append(args, "-no-progress")
	}
	args = append(args, "-processors", fmt.Sprint(processors(opts.Processors)))
	if opts.MemMB > 0 {
		args = append(args, "-mem", fmt.Sprintf("%dM", opts.MemMB))
	}
	if opts.BlockSize != "" {
		args = append(args, "-b", opts.BlockSize)
	}
	for _, word := range translation {
		args = append(args, utils.ShellWord(word))
	}
	if opts.CompressArgs != "" {
		args = append(args, opts.CompressArgs)
	}
	// mksquashfs packs a file it cannot read as an empty one, or leaves it out, and still exits 0, so its messages are read.
	return fmt.Sprintf(`trap 'exit 130' INT TERM
errs=$(mktemp)
trap 'rm -f "$errs"' EXIT
rc=0
%s %s 2>"$errs" || rc=$?
cat "$errs" >&2
if grep -qE ', (creating empty file|ignoring|skipping)' "$errs"; then
	echo "a file or folder could not be read" >&2
	exit 1
fi
exit $rc
`, utils.ShellWord(mksquashfsBin), strings.Join(args, " "))
}
