package build

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/libexec"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/runtime/container"
	execpkg "github.com/condatainer/condatainer/internal/runtime/exec"
	"github.com/condatainer/condatainer/internal/utils"
)

// getAllBaseDirs returns all configured base directories that actually exist
func getAllBaseDirs() []string {
	var dirs []string

	addIfExists := func(dir string) {
		if dir == "" {
			return
		}
		if _, err := os.Stat(dir); err == nil {
			dirs = append(dirs, dir)
		}
	}

	addIfExists(config.GetExtraRootDir())
	addIfExists(config.GetRootDir())
	addIfExists(config.GetScratchDataDir())
	addIfExists(config.GetUserDataDir())

	return dirs
}

// buildScript runs a recipe as a shell script inside the base image, with its
// dependencies mounted, and packs what it wrote. buildDeps also builds any
// dependency that is missing.
func (b *BuildObject) buildScript(ctx context.Context, buildDeps bool) error {
	targetPath := b.tgt.Path
	log := logging.FromContext(ctx)

	if skip, err := checkShouldBuild(b); skip || err != nil {
		b.Cleanup(err != nil) //nolint:errcheck
		return err
	}

	// A planned pull needs neither the toolchain nor the dependencies: only the
	// build it may fall back to does.
	planned := b.prebuilt.choice == prebuiltPull
	if !planned {
		if err := ensureMicromamba(ctx); err != nil {
			b.Cleanup(true) //nolint:errcheck
			return err
		}
	}

	if err := b.createBuildLock(); err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}
	defer b.removeBuildLock()
	preparedPath := b.tgt.Prepared

	if planned {
		if pulled, err := b.tryPrebuilt(ctx); err != nil || pulled {
			b.Cleanup(err != nil) //nolint:errcheck
			return err
		}
		if err := ensureMicromamba(ctx); err != nil {
			b.Cleanup(true) //nolint:errcheck
			return err
		}
	}

	// Data equivalence includes dependency equivalence, so dependencies must be
	// present before deciding whether a published artifact can substitute — unless
	// planning already decided. This still happens before creating the target's
	// workspace or running its recipe.
	if err := b.buildDependencies(ctx, buildDeps); err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}
	if !planned {
		if pulled, err := b.tryPrebuilt(ctx); err != nil || pulled {
			b.Cleanup(err != nil) //nolint:errcheck
			return err
		}
	}

	// Sources are part of the identity, so they must arrive before it can be
	// predicted. This costs a download that an installed artifact would have
	// made unnecessary, and saves the build behind it — which for the recipes
	// that declare sources is hours against gigabytes.
	if err := b.fetchDeclaredSources(ctx); err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}

	// Dependencies are resolved and sources fetched by now, so the identity this
	// build would produce is fully determined — and under --store that, not the
	// name, decides whether there is anything to do.
	if b.skipIfInstalled(ctx) {
		b.Cleanup(false) //nolint:errcheck
		return nil
	}

	// A pulled artifact does not need the local build base. Resolve it only once
	// registry acquisition has declined and recipe execution will actually run.
	if err := b.resolveBase(ctx); err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}

	log.Info("Building overlay", "overlay", filepath.Base(targetPath))

	if err := prepareBuildWorkspace(ctx, b); err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}

	log.Info("Populating overlay", "overlay", filepath.Base(targetPath), "source", b.buildSource)

	if err := b.runBuildScript(ctx); err != nil {
		b.Cleanup(true)
		return err
	}
	b.captureCommonBuildTools(ctx)

	// After the build, so every dependency it needed is installed and can be
	// read for the identity its records pin.
	if err := b.deriveKeys(ctx); err != nil {
		b.Cleanup(true)
		return err
	}

	metaDir, err := stageMetadata(ctx, b)
	if err != nil {
		b.Cleanup(true)
		return err
	}

	if err := b.packOutput(ctx, metaDir, preparedPath); err != nil {
		return err
	}

	utils.ShareWithParentGroup(preparedPath)

	installed, err := b.publish(preparedPath, targetPath)
	if err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}

	log.Info("Overlay ready", "kind", "success", "path", installed)
	b.Cleanup(false)
	return nil
}

// buildDependencies checks for missing dependencies and optionally builds them.
func (b *BuildObject) buildDependencies(ctx context.Context, buildDeps bool) error {
	missingDeps, err := b.GetMissingDependencies()
	if err != nil {
		return fmt.Errorf("failed to check dependencies: %w", err)
	}
	if len(missingDeps) == 0 {
		return nil
	}

	depList := strings.Join(missingDeps, ", ")

	// A locked rebuild is handed exact paths, so a miss is a vanished file, not
	// something to resolve by name. Building it here would consult the catalog,
	// which is what a locked rebuild refuses to do.
	if b.locked {
		return fmt.Errorf("dependency images for %s are no longer present: %s", b.spec.Image.Name, depList)
	}

	if !buildDeps {
		logging.FromContext(ctx).Error("Missing dependencies", "overlay", filepath.Base(b.tgt.Path), "deps", depList)
		return fmt.Errorf("missing dependencies for %s: %s. Please install them first", b.spec.Image.Name, depList)
	}

	logging.FromContext(ctx).Info("Building missing dependencies", "kind", "note",
		"overlay", filepath.Base(b.tgt.Path), "deps", depList)

	writableImagesDir, err := config.GetWritableImagesDir()
	if err != nil {
		return fmt.Errorf("no writable images directory found: %w", err)
	}

	// Each is resolved to one release as the plan resolves a #DEP:, and built under that name.
	cat, err := config.OpenCatalog(ctx)
	if err != nil {
		return err
	}
	r := newResolver(cat, InstalledVersions(nil))
	for _, dep := range missingDeps {
		parsed, err := module.ParseDep(dep)
		if err != nil {
			return err
		}
		node, err := r.resolveOne(ctx, parsed, false)
		if err != nil {
			return fmt.Errorf("failed to resolve dependency %s: %w", dep, err)
		}
		release := node.Name()
		depObj, err := NewBuildObject(ctx, release, false, writableImagesDir, false)
		if err != nil {
			return fmt.Errorf("failed to create build object for dependency %s: %w", release, err)
		}
		if err := depObj.Build(ctx, false); err != nil {
			return fmt.Errorf("failed to build dependency %s: %w", release, err)
		}
	}

	logging.FromContext(ctx).Info("All dependencies built", "kind", "success", "overlay", filepath.Base(b.tgt.Path))
	return nil
}

// toolchain returns the self-provisioned toolchain's directory and bin/, and
// whether one is provisioned. buildScript provisions micromamba before this runs.
func toolchain() (dir, bin string, ok bool) {
	dir, ok = libexec.Dir()
	if !ok {
		return "", "", false
	}
	bin, _ = libexec.BinDir()
	return dir, bin, true
}

// toolchainPathLine appends the toolchain's bin/ to PATH, or is empty without
// one. Appended, so a tool the base or an overlay provides always wins and the
// toolchain only fills a gap.
func toolchainPathLine(bin string) string {
	if bin == "" {
		return ""
	}
	return `export PATH="$PATH":` + shellQuote(bin)
}

// ErrTestFailed reports a #TEST: command that exited non-zero, so the build produced no overlay.
var ErrTestFailed = errors.New("a #TEST: command failed")

// testFailedExit is the exit status the container script gives a failed test, so it is told apart from a failed build script.
const testFailedExit = 86

// testScript runs each #TEST: command after the build script, stopping at the first that exits non-zero.
//   - A test sees the overlay as it will be loaded: an app's bin/ first on PATH, and the recipe's #ENV: variables with {prefix} filled.
//   - Each runs in its own bash, so a test cannot change what the next one sees.
func testScript(tests []string, kind artifact.Type, prefix string, env []meta.EnvVar) string {
	if len(tests) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("(\n")
	if kind == artifact.TypeApp {
		fmt.Fprintf(&b, "export PATH=%s:\"$PATH\"\n", shellQuote(prefix+"/bin"))
	}
	for _, e := range env {
		if validEnvName(e.Key) {
			fmt.Fprintf(&b, "export %s=%s\n", e.Key, shellQuote(strings.ReplaceAll(e.Value, "{prefix}", prefix)))
		}
	}
	for _, test := range tests {
		quoted := shellQuote(test)
		fmt.Fprintf(&b, "echo \"Test: \"%s\nbash -c %s || { echo \"Test failed: \"%s; exit %d; }\n", quoted, quoted, quoted, testFailedExit)
	}
	b.WriteString(")\n")
	return b.String()
}

// validEnvName reports whether name can be exported by a shell.
func validEnvName(name string) bool {
	if name == "" || name[0] >= '0' && name[0] <= '9' {
		return false
	}
	for _, r := range name {
		if r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// buildExecOpts constructs the exec.Options for running the build script inside
// the container, and the IO it runs with.
func (b *BuildObject) buildExecOpts() (execpkg.Options, execpkg.IO, error) {
	// The recipe's whole environment is a projection of Spec and Options — see
	// buildEnv. A backend does not assemble it, so every launch path agrees.
	envSettings := buildEnv(b.spec, Options{Update: b.update, ScriptSpecs: b.scriptSpecs})

	// The payload's install prefix, as the recipe sees it via $CNT_BUILD_PREFIX.
	prefix := b.spec.Image.Prefix
	if prefix == "" {
		prefix = "/cnt/" + b.spec.Image.Name
	}

	// The self-provisioned toolchain, when there is one: a recipe can call
	// micromamba where Conda's own path cannot do what it needs.
	toolchainDir, toolchainBin, hasToolchain := toolchain()
	if hasToolchain {
		envSettings = append(envSettings, micromambaEnv()...)
	}

	bashScript := fmt.Sprintf(`
trap 'exit 130' INT TERM
%s
mkdir -p $TMPDIR
bash -euo pipefail %s
if [ $? -ne 0 ]; then
    echo "Build script %s failed."
    exit 1
fi
`, toolchainPathLine(toolchainBin), b.buildSource, b.buildSource) + testScript(b.tests, b.spec.Image.Type, prefix, b.spec.Image.Env)

	depOverlays, err := dependencyOverlays(b.spec.Dependencies)
	if err != nil {
		slog.Default().Warn("Failed to resolve dependency overlays", "err", err)
	}

	overlays := depOverlays

	baseDirs := getAllBaseDirs()
	if hasToolchain {
		baseDirs = append(baseDirs, toolchainDir)
	}
	bindDirs := container.DeduplicateBindPaths(baseDirs)
	// Bind the leaf, not /cnt: covering /cnt would hide every dependency overlay
	// mounted beside it. prepareBuildWorkspace created it.
	bindDirs = append(bindDirs,
		filepath.Join(b.ws.CntDir, b.spec.Image.Name)+":"+prefix,
		b.ws.TmpDir+":"+ScratchPath)

	// Fetched sources, read-only: the digest recorded for each describes the
	// bytes that arrived, so a recipe that rewrote one in place would leave the
	// record naming something that is gone. A recipe that needs to alter a
	// source copies it into $CNT_BUILD_TMPDIR first.
	if len(b.spec.Source.Fetched) > 0 {
		bindDirs = append(bindDirs, b.sourceDir()+":"+SourcePath+":ro")
		envSettings = append(envSettings, sourceEnvFor(b.spec.Source.Fetched)...)
	}

	opts := execpkg.Options{
		BaseImage:   b.spec.Base,
		Overlays:    overlays,
		BindPaths:   bindDirs,
		EnvSettings: envSettings,
		Command:     []string{"/bin/bash", "-c", bashScript},
		HidePrompt:  true,
		WritableImg: false,

		ApptainerFlags: []string{"--writable-tmpfs"},
	}

	// The recipe reads nothing on stdin.
	return opts, execpkg.IO{}, nil
}

// runBuildScript sets up a context watcher and runs the build script.
func (b *BuildObject) runBuildScript(ctx context.Context) error {
	opts, ioStreams, err := b.buildExecOpts()
	if err != nil {
		return err
	}

	logging.FromContext(ctx).Debug("running build script",
		"name", b.spec.Image.Name, "overlays", opts.Overlays, "bindPaths", opts.BindPaths, "passThruStdin", opts.PassThruStdin)

	done := watchContext(ctx, "build script")
	defer close(done)

	if ioStreams.IsZero() {
		ioStreams = execpkg.IOFromContext(ctx)
	}
	bin, err := execpkg.RunWithBin(ctx, opts, ioStreams)
	b.apptainerBin = bin
	if err != nil {
		if isCancelledByUser(err) {
			return ErrBuildCancelled
		}
		if exitedWith(err, testFailedExit) {
			return fmt.Errorf("%w: %s", ErrTestFailed, b.spec.Image.Name)
		}
		return fmt.Errorf("build script %s failed: %w", b.buildSource, err)
	}

	return nil
}

// packOutput squashes the payload and the staged metadata into the target image.
// The payload is packed from its build directory, whose basename is cnt.
// metaDir is a second archive root and may be empty.
func (b *BuildObject) packOutput(ctx context.Context, metaDir, preparedPath string) error {
	log := logging.FromContext(ctx)
	isData := b.spec.Image.Type == artifact.TypeData

	payloadDir := filepath.Join(b.ws.CntDir, b.spec.Image.Name)
	if entries, err := os.ReadDir(payloadDir); err != nil || len(entries) == 0 {
		b.Cleanup(true)
		return fmt.Errorf("build produced no files in %s", payloadDir)
	}
	log.Info("Creating SquashFS", "source", b.ws.CntDir, "overlay", filepath.Base(b.tgt.Path))
	if err := createSquashfs(ctx, b, isData, b.ws.CntDir, metaDir, preparedPath); err != nil {
		b.Cleanup(true)
		return err
	}
	return nil
}

// describeCondaPackage fills in the description from anaconda.org, so a Conda
// image says what it is without a recipe to take a #DESC: from. Skipped for
// multi-package and YAML builds; a failed lookup leaves the description empty.
func (b *BuildObject) describeCondaPackage() {
	if b.packageName == "" || b.buildSource != "" || b.spec.Image.Description != "" {
		return
	}
	b.spec.Image.Description = conda.FetchCondaSummary(b.packageName, conda.Channels())
}
