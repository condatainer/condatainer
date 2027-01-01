package build

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/runtime/apptainer"
	"github.com/condatainer/condatainer/internal/utils"
)

// buildDef builds an image from an Apptainer definition, real or synthesized
// from a scheme:// URI. Apptainer writes a sandbox, the staged metadata is
// copied into it, and it is packed to .sqf like every other build.
func (b *BuildObject) buildDef(ctx context.Context) error {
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

	// Ensure the tmp directory exists before apptainer tries to write the sandbox there.
	if err := ensureWorkspaceRoot(b); err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}

	// Resolve the definition source. A scheme:// source (docker://ubuntu:22.04)
	// has no def file, so synthesize one from the URI; a real .def gets its {{key}}
	// placeholders substituted (Apptainer reads directives like From: verbatim).
	defSource := b.buildSource
	if strings.Contains(b.buildSource, "://") {
		synthPath, err := synthesizeDefFromURI(b.buildSource, b.ws.Root)
		if err != nil {
			b.Cleanup(true) //nolint:errcheck
			return fmt.Errorf("failed to synthesize def from %s: %w", b.buildSource, err)
		}
		defSource = synthPath
	}

	defData, err := os.ReadFile(defSource)
	if err != nil {
		b.Cleanup(true) //nolint:errcheck
		return fmt.Errorf("failed to read definition %s: %w", defSource, err)
	}

	if err := checkBootstrapAgents(defData); err != nil {
		b.Cleanup(true) //nolint:errcheck
		return fmt.Errorf("%s: %w", filepath.Base(defSource), err)
	}

	// A synthesized definition is the only record of what a scheme:// build was.
	b.captureSynthesizedRecipe(defSource, defData)

	// Before the build: the digest goes into the identity record and into the
	// definition Apptainer is handed, so asking after the pull would be too late.
	b.resolveUpstream(ctx, defData)

	if err := b.fetchDeclaredInputs(ctx); err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}

	// The identity holds the recipe, the upstream digests and the input digests, so all are read first.
	if b.skipIfInstalled(ctx) {
		b.Cleanup(false) //nolint:errcheck
		return nil
	}
	if err := b.refuseSameInUse(func() (meta.KeyRef, error) { return b.PredictIdentity(ctx) }); err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}

	log.Info("Building " + b.Label())

	// Resolved directly, not via captureCommonBuildTools: a def build must run
	// apptainer build regardless, so this is a hard prerequisite rather than a
	// best-effort diagnostic.
	bin, err := apptainer.Resolve(apptainer.Need{Fakeroot: true})
	if err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}
	b.apptainerBin = bin
	b.captureCommonBuildTools(ctx)

	// A def build stages its metadata *into* the definition, so the records are
	// written before Apptainer runs — possible only because the upstream digest
	// was resolved above rather than read off the finished image.
	if err := b.deriveKeys(ctx); err != nil {
		b.Cleanup(true)
		return err
	}

	metaDir, err := stageMetadata(ctx, b)
	if err != nil {
		b.Cleanup(true)
		return err
	}

	// Pin the bootstrap. The metadata is copied into the sandbox after the build.
	buildDefSource, err := writePinnedDef(defSource, b.ws.Root, b.spec.Source.Upstreams())
	if err != nil {
		b.Cleanup(true) //nolint:errcheck
		return fmt.Errorf("failed to prepare pinned def: %w", err)
	}

	// A %post gets a copy of the definition with lines added. record stays the definition without them.
	record, err := os.ReadFile(buildDefSource)
	if err != nil {
		b.Cleanup(true) //nolint:errcheck
		return fmt.Errorf("failed to read definition %s: %w", buildDefSource, err)
	}
	added, err := b.writeBuildDef(record)
	if err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}
	if added != "" {
		buildDefSource = added
	}

	log.Debug("running apptainer build", "source", b.buildSource)

	// %post gets an empty /tmp. apptainer build has no --no-mount, so a bind
	// replaces the host's.
	hostTmp, err := b.emptyTmpDir()
	if err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}

	buildOpts := &apptainer.BuildOptions{
		Bin:       bin,
		Force:     false,
		NoCleanup: false,
		Sandbox:   true,
		TmpDir:    b.ws.BaseRoot,
		// A Red Hat based image ships unreadable and read-only entries that
		// mksquashfs would pack as empty files and Cleanup could not remove.
		Additional: []string{"--fix-perms", "--bind", hostTmp + ":/tmp"},
	}

	if err := apptainer.Build(ctx, b.ws.Sandbox, buildDefSource, buildOpts); err != nil {
		b.Cleanup(true)
		if interrupted(err) {
			return ErrBuildCancelled
		}
		return stepFailed("the definition build", err)
	}

	// The build goes on without it: what cannot be read is then left out, and Cleanup warns.
	if err := ownSandbox(ctx, bin, b.ws.Sandbox); err != nil {
		if ctx.Err() != nil {
			b.Cleanup(true) //nolint:errcheck
			return ErrBuildCancelled
		}
		log.Debug("could not take over the entries of another user", "err", err)
	}

	if added != "" {
		if err := removeAdded(b.ws.Sandbox, record); err != nil {
			b.Cleanup(true) //nolint:errcheck
			return err
		}
	}

	// Every .def build gets this check, not only the configured default root:
	// any os build can end up chosen as the exec root at runtime (root
	// selection is per-invocation, not a declared type), so any of them may
	// need to run a script/conda build inside it later.
	if err := checkBash(b.ws.Sandbox); err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}

	// The metadata goes in after the build rather than through a %files section:
	// a sandbox is a host directory, so it can simply be written into.
	if err := copyMetaIntoSandbox(metaDir, b.ws.Sandbox); err != nil {
		b.Cleanup(true) //nolint:errcheck
		return err
	}

	if err := createSquashfs(ctx, b, false, b.ws.Sandbox, "", preparedPath); err != nil {
		os.Remove(preparedPath) //nolint:errcheck
		b.Cleanup(true)
		return err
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

// synthesizeDefFromURI generates a definition from a scheme:// URI such as
// docker://ubuntu:22.04 — the scheme becomes the bootstrap agent, the rest the
// reference, and the URI is written as #DESC:/#URL: headers so it reaches the
// metadata.
func synthesizeDefFromURI(uri, tmpDir string) (string, error) {
	scheme, from, ok := strings.Cut(uri, "://")
	if !ok || scheme == "" || from == "" {
		return "", fmt.Errorf("not a valid source URI: %s", uri)
	}
	// The directive lines are byte for byte what Apptainer synthesizes for the
	// same URI and stores at /.singularity.d/Singularity — lowercase keys and a
	// trailing blank line — so an image built either way derives one recipe
	// digest. The #-headers are stripped before hashing and only feed metadata.
	content := fmt.Sprintf(
		"#DESC:Built from %s\n"+
			"#URL:%s\n"+
			"# Auto-generated by CondaTainer on %s\n"+
			"bootstrap: %s\n"+
			"from: %s\n\n",
		uri, uri, time.Now().Format("2006-01-02"), scheme, from,
	)
	tmpPath := filepath.Join(tmpDir, "cnt-synth.def")
	if err := os.WriteFile(tmpPath, []byte(content), utils.PermFile); err != nil {
		return "", fmt.Errorf("failed to write synthesized def: %w", err)
	}
	return tmpPath, nil
}

// writePinnedDef returns a definition that builds from cleanDefPath with its Bootstrap pinned to pinDigest, so an upstream retagged mid-build cannot leave the identity record describing bytes the image does not contain.
//   - Only this transient copy is rewritten; /.cnt/recipe keeps the definition as written.
//   - An unchanged definition is built in place.
func writePinnedDef(cleanDefPath, tmpDir string, from []meta.From) (string, error) {
	absClean, err := filepath.Abs(cleanDefPath)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(absClean)
	if err != nil {
		return "", fmt.Errorf("failed to read def file: %w", err)
	}
	pinned, changed := pinDefinition(data, from)
	if !changed {
		return absClean, nil
	}
	tmpPath := filepath.Join(tmpDir, "cnt-pinned.def")
	if err := os.WriteFile(tmpPath, pinned, utils.PermFile); err != nil {
		return "", fmt.Errorf("failed to write pinned def: %w", err)
	}
	return tmpPath, nil
}

// copyMetaIntoSandbox places the staged metadata at <sandbox>/.cnt, where the
// pack picks it up as part of the tree. An empty metaDir stages nothing.
func copyMetaIntoSandbox(metaDir, sandbox string) error {
	if metaDir == "" {
		return nil
	}
	dest := filepath.Join(sandbox, meta.DirName)
	if err := utils.MkdirAllShared(dest); err != nil {
		return fmt.Errorf("failed to create %s: %w", dest, err)
	}
	entries, err := os.ReadDir(metaDir)
	if err != nil {
		return fmt.Errorf("failed to list staged metadata %s: %w", metaDir, err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(metaDir, entry.Name()))
		if err != nil {
			return fmt.Errorf("failed to read staged metadata %s: %w", entry.Name(), err)
		}
		if err := os.WriteFile(filepath.Join(dest, entry.Name()), data, utils.PermFile); err != nil {
			return fmt.Errorf("failed to stage %s into the sandbox: %w", entry.Name(), err)
		}
	}
	return nil
}

// checkBash refuses a sandbox with no bash — any .def build is a candidate
// root at runtime, not only the configured default, so this runs for every
// one of them.
func checkBash(sandbox string) error {
	info, err := os.Stat(filepath.Join(sandbox, utils.BashPath))
	if err != nil || info.Mode()&0o111 == 0 {
		return fmt.Errorf("this base provides no /%s; every build runs inside the base and needs it", utils.BashPath)
	}
	return nil
}
