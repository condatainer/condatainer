package build

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/image/freeze"
	"github.com/condatainer/condatainer/internal/image/sif"
	"github.com/condatainer/condatainer/internal/image/tool"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/module"
	execpkg "github.com/condatainer/condatainer/internal/runtime/exec"
	"github.com/condatainer/condatainer/internal/toolpath"
	"github.com/condatainer/condatainer/internal/utils"
)

// foreignRoot is a container root condatainer did not build: a .sif or an
// Apptainer sandbox directory, handed to -f already built. buildForeign packs
// it into a real .sqf instead of running apptainer.Build.
type foreignRoot struct {
	path    string // the .sif file or sandbox directory passed to -f
	sandbox bool   // true when path is already a plain directory
	boot    bootstrap
	digest  string // labels.json's base-image digest, or meta.Unrecorded
}

// FromForeignRoot creates a BuildObject that packs an already-built .sif or
// Apptainer sandbox directory into a real .sqf, carrying identity and
// equivalence derived from the root's own embedded build record rather than
// left absent. It is separate from FromExternalSource because an import has
// nothing left to fetch: the identity is read from what the root was built
// from, not resolved beforehand.
func FromForeignRoot(ctx context.Context, targetPrefix, source, imagesDir string, update bool, opts ...Option) (*BuildObject, error) {
	sandbox := utils.IsSandboxDir(source)
	if !sandbox && !utils.IsSif(source) {
		return nil, fmt.Errorf("%s is neither a .sif nor an Apptainer sandbox directory", source)
	}
	if !sandbox {
		if err := sif.CheckFormat(source); err != nil {
			return nil, fmt.Errorf("%s %w", source, err)
		}
	}

	boot, digest, err := readForeignBootstrap(source, sandbox)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", source, err)
	}
	if err := allowedForeignBootstrap(boot.Agent); err != nil {
		return nil, fmt.Errorf("%s: %w", source, err)
	}

	if !sandbox {
		if arch, err := sif.Arch(source); err == nil && arch != runtime.GOARCH {
			return nil, fmt.Errorf("%s was built for %s, this host is %s: it would pack but never run here",
				source, arch, runtime.GOARCH)
		}
	}

	nameVersion := nameFor(module.Normalize(filepath.Base(targetPrefix)), opts)
	externalTyp := recipe.DeriveType(nameVersion, "", true, "")

	targetDir := tmpRootForExternal(filepath.Dir(targetPrefix), externalTyp, true)
	if absDir, err := filepath.Abs(targetDir); err == nil {
		targetDir = absDir
	}
	// isDef=false here, deliberately unlike targetDir's selection above: this
	// build never asks Apptainer to write a sandbox, so ws.Sandbox must stay
	// empty — packSources reads straight from the foreign root instead.
	ws := workspaceFor(nameVersion, targetDir, false)

	logging.FromContext(ctx).Debug("creating foreign-root build object",
		"nameVersion", nameVersion, "source", source, "sandbox", sandbox, "targetPrefix", targetPrefix)

	base := &BuildObject{
		spec:        Spec{Image: ImageSpec{Name: nameVersion, Type: externalTyp}},
		ws:          ws,
		tgt:         targetFor(targetPrefix + ".sqf"),
		buildSource: source,
		update:      update,
		buildType:   BuildTypeDef,
		foreignRoot: &foreignRoot{path: source, sandbox: sandbox, boot: boot, digest: digest},
		description: applyOptions(opts).description,
	}
	base.overrideDescription()
	if err := base.refuseBusyLock(ctx); err != nil {
		return nil, err
	}
	return base, nil
}

// readForeignBootstrap reads what a foreign root was built on from its own
// /.singularity.d metadata, never by resolving the reference again, which would
// follow a tag that has moved since this root was built.
//   - The directives are the last stage's, the one the root is made of.
//   - The digest is labels.json's, which names that stage.
func readForeignBootstrap(path string, sandbox bool) (bootstrap, string, error) {
	read := sif.ReadFile
	if sandbox {
		read = readSandboxFile
	}

	def, err := read(path, ".singularity.d/Singularity")
	if err != nil {
		return bootstrap{}, "", fmt.Errorf("no build record at .singularity.d/Singularity: %w", err)
	}
	stages := splitStages(def)
	boot := parseBootstrap(stages[len(stages)-1])

	digest := meta.Unrecorded
	if raw, err := read(path, ".singularity.d/labels.json"); err == nil {
		digest = digestFromLabels(raw)
	}
	return boot, digest, nil
}

// readSandboxFile reads one file out of an unpacked container root, the same
// shape sif.ReadFile has, so readForeignBootstrap can use either through one
// variable.
func readSandboxFile(root, inner string) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(root, inner))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", tool.ErrFileNotFound, inner)
	}
	return data, err
}

// digestFromLabels reads the base-image digest Apptainer stamped into
// labels.json at build time. Absent on many real .sif files — an older
// Apptainer/Singularity version never wrote it — so a missing or unparsable
// label is not an error, just no digest.
func digestFromLabels(raw []byte) string {
	var labels map[string]string
	if err := json.Unmarshal(raw, &labels); err != nil {
		return meta.Unrecorded
	}
	if d := labels["org.opencontainers.image.base.digest"]; d != "" {
		return d
	}
	return meta.Unrecorded
}

// allowedForeignBootstrap refuses every bootstrap agent that cannot be
// rebuilt from a fresh machine.
//   - library and shub are not supported.
//   - localimage and scratch name nothing reproducible elsewhere.
//   - yum, zypper and debootstrap have no single pinnable reference the identity model represents.
func allowedForeignBootstrap(agent string) error {
	switch agent {
	case "docker", "oras":
		return nil
	case "":
		return errors.New("no Bootstrap: agent recorded; cannot determine what this root was built from")
	default:
		return fmt.Errorf("built from bootstrap agent %q, which cannot be rebuilt from a fresh machine; "+
			"only docker:// and oras:// sources can be imported", agent)
	}
}

// buildForeign packs a foreign root (see FromForeignRoot) into a real .sqf.
// It shares every generic stage with buildDef — the lock, the prebuilt check,
// key derivation, metadata staging, publish — and replaces only the two
// things a live build does that an already-built root cannot: there is no
// apptainer.Build, and the upstream digest comes from the root's own record
// instead of resolveUpstream.
func (b *BuildObject) buildForeign(ctx context.Context) error {
	fr := b.foreignRoot
	targetPath := b.tgt.Path
	log := logging.FromContext(ctx)

	if skip, err := checkShouldBuild(b); skip || err != nil {
		b.Cleanup(err != nil) //nolint:errcheck
		return err
	}
	if skip, err := b.createBuildLock(ctx); skip || err != nil {
		b.Cleanup(err != nil) //nolint:errcheck
		return err
	}
	defer b.removeBuildLock()
	preparedPath := b.tgt.Prepared
	if pulled, err := b.tryPrebuilt(ctx); err != nil || pulled {
		b.Cleanup(err != nil) //nolint:errcheck
		return err
	}
	if b.skipIfInstalled(ctx) {
		b.Cleanup(false) //nolint:errcheck
		return nil
	}
	if err := b.refuseSameInUse(func() (meta.KeyRef, error) { return b.PredictIdentity(ctx) }); err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}

	log.Info("Importing " + b.Label())

	if err := ensureWorkspaceRoot(b); err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}

	// The same directive lines a live build from this source would produce, so
	// the recipe hash matches an equivalent fresh `create --from`.
	uri := fr.boot.Agent + "://" + fr.boot.From
	defPath, err := synthesizeDefFromURI(uri, b.ws.Root)
	if err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}
	defData, err := os.ReadFile(defPath)
	if err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}
	b.captureSynthesizedRecipe(defPath, defData)
	b.spec.Source.Definition.From = []meta.From{{Bootstrap: fr.boot.Agent, Ref: fr.boot.From, Digest: fr.digest}}

	if err := b.deriveKeys(ctx); err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}

	metaDir, err := stageMetadata(ctx, b)
	if err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}

	if fr.sandbox {
		if err := checkBash(fr.path); err != nil {
			b.Cleanup(true) //nolint:errcheck
			return err
		}
		if err := createSquashfs(ctx, b, false, fr.path, metaDir, preparedPath); err != nil {
			os.Remove(preparedPath) //nolint:errcheck
			b.Cleanup(true)
			return err
		}
	} else {
		if err := sif.RequireBash(fr.path); err != nil {
			b.Cleanup(true) //nolint:errcheck
			return err
		}
		if err := packFromSIF(ctx, b, fr.path, metaDir, preparedPath); err != nil {
			os.Remove(preparedPath) //nolint:errcheck
			b.Cleanup(true)
			return err
		}
	}
	utils.ShareWithParentGroup(preparedPath)

	installed, err := b.publish(ctx, preparedPath, targetPath)
	if err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}

	b.logInstalled(ctx, installed)
	b.Cleanup(false)
	return nil
}

// packFromSIF mounts a .sif's primary SquashFS partition read-only via
// squashfuse, at the partition's own byte offset, inside freeze.MountedRun's
// apptainer job, and packs it plus metaDir directly.
func packFromSIF(ctx context.Context, b *BuildObject, sifPath, metaDir, targetPath string) error {
	if absTarget, err := filepath.Abs(targetPath); err == nil {
		targetPath = absTarget
	}
	mksquashfsBin, err := toolpath.Resolve("mksquashfs")
	if err != nil {
		return err
	}
	squashfuseBin, err := freeze.FindSquashfuse()
	if err != nil {
		return err
	}
	part, err := sif.PrimarySystemPartition(sifPath)
	if err != nil {
		return err
	}

	mnt := filepath.Join(b.ws.TmpDir, "import-mnt")
	if err := os.MkdirAll(mnt, 0o755); err != nil {
		return fmt.Errorf("create import mountpoint: %w", err)
	}
	defer os.RemoveAll(mnt)

	ncpus := b.effectiveNcpus()
	compressArgs := CompressArgs()
	blockSize := BlockSize()
	io := execpkg.IOFromContext(ctx)

	logging.FromContext(ctx).Info("Packing " + b.Label())
	script := squashfsScript(mksquashfsBin, []string{mnt, metaDir}, targetPath, ncpus, b.packMemoryMB(), blockSize, compressArgs, true)
	offsetArg := "offset=" + strconv.FormatInt(part.Offset, 10)

	mounts := []freeze.Mount{{Bin: squashfuseBin, Args: []string{"-o", offsetArg, sifPath}, Path: mnt}}
	if err := utils.CreateFileEmpty(targetPath); err != nil {
		return fmt.Errorf("cannot create %s: %w", targetPath, err)
	}
	stopFlush := flushWhilePacking(targetPath)
	runErr := freeze.MountedRun(ctx, mounts, []string{sifPath, metaDir, targetPath, mksquashfsBin}, script, io)
	stopFlush()
	if runErr != nil {
		if interrupted(runErr) {
			return ErrBuildCancelled
		}
		return stepFailed("packing the overlay", runErr)
	}
	return nil
}
