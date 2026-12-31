package build

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"syscall"

	"log/slog"

	"github.com/condatainer/condatainer/internal/artifact/compare"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/image/producer"
	"github.com/condatainer/condatainer/internal/libexec"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
)

// cachedInstalledOverlays is the set of "name/version" strings for all overlays found
// across all image search paths. Nil means the cache is cold or has been invalidated.
// installedMu guards it; a set that was returned is never written to.
var (
	cachedInstalledOverlays map[string]bool
	installedMu             sync.Mutex
)

// Kept as the build package's spelling for tests and documentation; producer
// owns the value and the path construction.
const preparedSuffix = producer.PreparedSuffix

// getInstalledOverlays returns the cached installed-overlay set, scanning all image
// search paths on a cold cache.
func getInstalledOverlays() map[string]bool {
	installedMu.Lock()
	defer installedMu.Unlock()
	if cachedInstalledOverlays != nil {
		return cachedInstalledOverlays
	}
	// No aliases: a #DEP: names an image exactly, so a bare name must not be
	// satisfied by the distro overlay that happens to share it.
	scan, err := image.ScanOverlays(image.ScanOptions{})
	if err != nil {
		slog.Default().Warn("Failed to read image directory", "err", err)
	}
	cachedInstalledOverlays = image.Names(scan)
	return cachedInstalledOverlays
}

func invalidateInstalledOverlays() {
	InvalidateInstalledOverlays()
}

// InvalidateInstalledOverlays clears the cached installed-overlay set built by
// getInstalledOverlays/InstalledVersions, and the runtime container package's
// own cache alongside it. Exported so a caller that builds outside this
// package — a "condatainer create" subprocess launched by internal/helper —
// can force the next InstalledVersions call to rescan.
func InvalidateInstalledOverlays() {
	installedMu.Lock()
	cachedInstalledOverlays = nil
	installedMu.Unlock()
	container.InvalidateInstalledOverlaysCache()
}

// checkShouldBuild returns (skip=true, nil) if the overlay already exists and update=false.
//   - In update mode, a protected overlay is an error. So is one in use that has no store to move to.
//   - storeOverflow never skips: the point of it is to produce a second identity of a name that is already installed, and whether this build is that second one cannot be known until it has been built and its keys read.
func checkShouldBuild(b *BuildObject) (skip bool, err error) {
	if !b.update && !b.storeOverflow && b.IsInstalled() {
		slog.Default().Info(b.Label() + " is already installed, skipped")
		return true, nil
	}
	if b.update && !b.storeOverflow {
		return false, CheckUpdate(b.spec.Image.Name, b.tgt.Path)
	}
	return false, nil
}

// CheckUpdate refuses to replace the overlay at path with a build of name: one that is protected, or in use with no store to move to. No file there is fine.
func CheckUpdate(name, path string) error {
	if !utils.FileExists(path) {
		return nil
	}
	err := image.CheckAvailable(path, true)
	if err == nil || errors.Is(err, image.ErrInUse) && addressedByName(name, path) {
		return nil
	}
	return fmt.Errorf("cannot update %s: %w", name, err)
}

// watchCancel reports a cancelled build once, as soon as ctx is cancelled. It returns the context to build with, and a stop to call with the build's error.
//   - A build interrupted below it, with ctx still live, is reported by stop.
//   - A step that claimed the report, such as a download, speaks instead. One that ends without speaking is reported by stop.
//   - A build started inside a watched one adds no second report.
func watchCancel(ctx context.Context, name string) (context.Context, func(error)) {
	if logging.InterruptFrom(ctx) != nil {
		return ctx, func(error) {}
	}
	ctx, interrupt := logging.WithInterrupt(ctx)
	var result error
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		select {
		case <-ctx.Done():
			if interrupt.Claimed() {
				<-done
			}
		case <-done:
			if ctx.Err() == nil && !errors.Is(result, ErrBuildCancelled) {
				return
			}
		}
		if !interrupt.Told() {
			logging.FromContext(ctx).Warn("Build cancelled: " + name)
		}
	}()
	return ctx, func(err error) {
		result = err
		close(done)
		<-finished
	}
}

// preparedPathFor derives where a build writes its output: beside the target,
// tagged with the lock owner so stale-lock cleanup can recompute it.
func preparedPathFor(targetPath string, info BuildLockInfo) string {
	return producer.PreparedPath(targetPath, info)
}

// ensureWorkspaceRoot creates the selected scratch root with its configured
// permissions, then the nested producer-private directory beneath it. The scratch
// root is also what a definition build hands apptainer as APPTAINER_TMPDIR, so
// creating it here is what makes that directory exist.
func ensureWorkspaceRoot(b *BuildObject) error {
	if b.ws.BaseRoot == config.GetTmpDir() {
		if _, err := config.EnsureTmpDir(); err != nil {
			return fmt.Errorf("failed to create tmp dir %s: %w", b.ws.BaseRoot, err)
		}
	} else if err := utils.EnsureTmpSubdir(b.ws.BaseRoot); err != nil {
		return fmt.Errorf("failed to create tmp dir %s: %w", b.ws.BaseRoot, err)
	}
	if err := utils.MkdirAllShared(b.ws.Root); err != nil {
		return fmt.Errorf("failed to create producer workspace %s: %w", b.ws.Root, err)
	}
	return nil
}

// Label is what messages call the build: what a locked build was given, else its name in an images directory, else the path of the file it writes.
func (b *BuildObject) Label() string {
	if b.label != "" {
		return b.label
	}
	if b.storeOverflow || b.addressedByName() {
		return b.spec.Image.Name
	}
	return utils.WorkingPath(b.tgt.Path)
}

// logInstalled says where publish put the build, by layer. path is what publish returned.
//   - A locked build says nothing: its caller checks the result before it installs it.
func (b *BuildObject) logInstalled(ctx context.Context, path string) {
	if b.locked {
		return
	}
	where := " installed"
	if path != b.tgt.Path {
		where = " installed in the store"
	}
	if b.storeOverflow || b.addressedByName() {
		where += config.LayerNote(path)
	}
	logging.FromContext(ctx).Info(b.Label()+where, "kind", "success")
}

// publish installs a finished build and reports where it landed.
//   - Ordinarily that is the flat target and one rename. An installed overlay that cannot be replaced is publishBeside's.
//   - Under storeOverflow the artifact is filed by its identity instead, which is what lets a second build of a name exist beside the first rather than being skipped.
func (b *BuildObject) publish(ctx context.Context, preparedPath, targetPath string) (string, error) {
	if b.storeOverflow {
		return b.publishToStore(preparedPath, targetPath)
	}
	err := atomicInstall(preparedPath, targetPath)
	if err == nil {
		return targetPath, nil
	}
	if b.addressedByName() && (errors.Is(err, image.ErrInUse) || errors.Is(err, image.ErrProtected)) {
		return b.publishBeside(ctx, preparedPath, targetPath, err)
	}
	return "", fmt.Errorf("cannot update %s: %w", b.spec.Image.Name, err)
}

// publishBeside installs a finished build without deleting the installed overlay, which refused the replacement with cause.
//   - In use: the installed overlay moves into the store and the build takes the name.
//   - In use and the same identity: refused, since the store cannot tell the two apart.
//   - Protected, or with no identity to file it under: it stays, and the build goes into the store.
func (b *BuildObject) publishBeside(ctx context.Context, preparedPath, targetPath string, cause error) (string, error) {
	log := logging.FromContext(ctx)
	old, readErr := compare.Read(targetPath)
	movable := errors.Is(cause, image.ErrInUse) && readErr == nil &&
		old.Unusable() == "" && old.Name == b.spec.Image.Name
	if !movable {
		path, err := b.publishToStore(preparedPath, targetPath)
		if err != nil {
			return "", err
		}
		if path == targetPath {
			return "", fmt.Errorf("cannot replace %s with a build of the same identity: %w", b.spec.Image.Name, cause)
		}
		log.Warn(fmt.Sprintf("%s was not replaced, the new build is in the store: %v", b.spec.Image.Name, cause))
		return path, nil
	}

	built, err := compare.Read(preparedPath)
	if err != nil {
		return "", fmt.Errorf("cannot read the finished build of %s: %w", b.spec.Image.Name, err)
	}
	if built.IdentityRef() == old.IdentityRef() {
		return "", fmt.Errorf("cannot replace %s with a build of the same identity: %w", b.spec.Image.Name, cause)
	}

	kept, err := store.SetAside(targetPath)
	if err != nil {
		return "", fmt.Errorf("cannot move the installed %s into the store: %w", b.spec.Image.Name, err)
	}
	if err := atomicInstall(preparedPath, targetPath); err != nil {
		if back := image.Replace(kept, targetPath); back != nil {
			return "", fmt.Errorf("%w; the installed overlay is at %s: %w", err, kept, back)
		}
		return "", err
	}
	log.Info(fmt.Sprintf("%s is in use, its old build moved into the store", b.spec.Image.Name), "kind", "note")
	return targetPath, nil
}

// addressedByName reports whether the target is the bare-name slot of an images directory, which has a store beside it.
func (b *BuildObject) addressedByName() bool {
	return addressedByName(b.spec.Image.Name, b.tgt.Path)
}

func addressedByName(name, path string) bool {
	return filepath.Base(path) == image.EncodeArtifactName(name)+".sqf" &&
		slices.Contains(config.GetImageSearchPaths(), filepath.Dir(path))
}

// refuseSameInUse refuses an update whose result is the installed overlay's own identity while that overlay is in use.
//   - predict is called only for an overlay in use. An identity it cannot give refuses nothing.
func (b *BuildObject) refuseSameInUse(predict func() (meta.KeyRef, error)) error {
	if !b.update || b.storeOverflow || !utils.FileExists(b.tgt.Path) {
		return nil
	}
	inUse := image.CheckAvailable(b.tgt.Path, true)
	if !errors.Is(inUse, image.ErrInUse) {
		return nil
	}
	want, err := predict()
	if err != nil || want.Empty() {
		return nil
	}
	if old, err := compare.Read(b.tgt.Path); err != nil || old.IdentityRef() != want {
		return nil
	}
	return fmt.Errorf("cannot replace %s with a build of the same identity: %w", b.spec.Image.Name, inUse)
}

// publishToStore files the finished build under its own identity.
//
//   - StoreOnly is not a choice: the build holds the producer lock on the flat
//     target, so flat placement would deadlock it against itself.
//   - Keys are regenerated from the packed output, so Commit refuses anything
//     that does not match the address it reserved.
func (b *BuildObject) publishToStore(preparedPath, targetPath string) (string, error) {
	artifact, err := compare.Read(preparedPath)
	if err != nil {
		os.Remove(preparedPath) //nolint:errcheck
		return "", fmt.Errorf("cannot file %s by identity: %w", filepath.Base(targetPath), err)
	}

	if reason := artifact.Unusable(); reason != "" {
		os.Remove(preparedPath) //nolint:errcheck
		return "", fmt.Errorf("cannot file %s by identity:\n%s", filepath.Base(targetPath), reason)
	}

	tx, err := store.Begin(artifact.Name, artifact.IdentityRef(), store.BeginOptions{
		ImagesDir: filepath.Dir(targetPath),
		Equiv:     artifact.EquivRef(),
		StoreOnly: true,
	})
	if err != nil {
		os.Remove(preparedPath) //nolint:errcheck
		return "", err
	}
	// An identical build is already installed. It cost the build but not the
	// disk, and the caller is told where the artifact actually is.
	if tx.Adopted != nil {
		os.Remove(preparedPath) //nolint:errcheck
		return tx.Adopted.Path, nil
	}
	defer tx.Abort()

	// Both paths are in one images root, so this is a rename and not a copy.
	if err := os.Rename(preparedPath, tx.Prepared); err != nil {
		os.Remove(preparedPath) //nolint:errcheck
		return "", fmt.Errorf("failed to stage %s in the store: %w", filepath.Base(targetPath), err)
	}
	candidate, err := tx.Commit()
	if err != nil {
		return "", err
	}
	invalidateInstalledOverlays()
	return candidate.Path, nil
}

// atomicInstall renames preparedPath over targetPath and invalidates the installed-overlay caches.
//   - The installed image is never removed first.
//   - One in use or protected is refused, and preparedPath is kept for the caller to place elsewhere.
func atomicInstall(preparedPath, targetPath string) error {
	if preparedPath != targetPath {
		err := image.Replace(preparedPath, targetPath)
		if errors.Is(err, image.ErrInUse) || errors.Is(err, image.ErrProtected) {
			return err
		}
		if err != nil {
			os.Remove(preparedPath) //nolint:errcheck
			return fmt.Errorf("failed to install overlay %s: %w", targetPath, err)
		}
	}
	invalidateInstalledOverlays()
	return nil
}

// prepareBuildWorkspace creates the build's host directories.
//   - Script and Conda builds only.
//   - A stale workspace is warned about and re-created, leaving a fetched build source intact.
func prepareBuildWorkspace(ctx context.Context, b *BuildObject) error {
	if err := ensureWorkspaceRoot(b); err != nil {
		return err
	}
	if err := b.CreateBuildDirs(ctx, false); err != nil {
		if !errors.Is(err, ErrBuildDirExists) {
			return fmt.Errorf("failed to create build dirs: %w", err)
		}
		logging.FromContext(ctx).Warn("Stale build directory found, cleaning up", "name", b.spec.Image.Name)
		if err := b.CreateBuildDirs(ctx, true); err != nil {
			return fmt.Errorf("failed to create build dirs: %w", err)
		}
	}

	// The payload is bound over the install prefix, so its leaf has to exist
	// before the container starts.
	payloadDir := filepath.Join(b.ws.CntDir, b.spec.Image.Name)
	if err := utils.MkdirAllShared(payloadDir); err != nil {
		return fmt.Errorf("failed to create payload dir %s: %w", payloadDir, err)
	}
	return nil
}

// interrupted reports whether a step ended because the build was told to stop: by its context, or by a signal that reached the step first.
//   - A step that was killed was not told to stop. The kernel kills one that runs out of memory.
func interrupted(err error) bool {
	if errors.Is(err, context.Canceled) {
		return true
	}
	return endedBy(err, syscall.SIGINT) || endedBySignal(err) == syscall.SIGTERM
}

// endedBy reports whether err is a process that sig ended, or a shell that reports so of its command.
func endedBy(err error, sig syscall.Signal) bool {
	return endedBySignal(err) == sig || exitedWith(err, 128+int(sig))
}

// endedBySignal returns the signal that ended the process err is of, or 0 when it exited by itself.
func endedBySignal(err error) syscall.Signal {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return status.Signal()
		}
	}
	return 0
}

// exitedWith reports whether err is a process that exited with code.
func exitedWith(err error, code int) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == code
}

// stepFailed says that a build step ended with an error, whose own output the user has already seen. It keeps err for errors.Is and errors.As.
func stepFailed(step string, err error) error {
	if endedBy(err, syscall.SIGKILL) {
		return &stepError{step + " was killed", err}
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() > 0 {
		return &stepError{fmt.Sprintf("%s failed (exit code %d)", step, exitErr.ExitCode()), err}
	}
	return fmt.Errorf("%s failed: %w", step, err)
}

// stepError is a short message that unwraps to the error it stands for.
type stepError struct {
	msg string
	err error
}

func (e *stepError) Error() string { return e.msg }
func (e *stepError) Unwrap() error { return e.err }

// hostname returns this host's full name, which is what a build lock records.
func hostname() string {
	return producer.Hostname()
}

// EffectiveResourceSpec resolves the resources a build runs with, in priority
// order:
//
//	DefaultSpec() → scriptSpecs.Spec (when HasDirectives=true) → scheduler job resources
func EffectiveResourceSpec(specs *model.ScriptSpecs) *model.ResourceSpec {
	return model.ResolveResourceSpecFrom(DefaultSpec(), scheduler.CurrentJobResources(), specs)
}

// acquireBuildLockFile creates the lock file, holds it and writes JSON metadata.
// Used by both BuildObject and graph.go's submitJob.
func acquireBuildLockFile(path string, info BuildLockInfo) (*utils.FileLock, error) {
	return producer.Claim(path, info)
}

// overwriteBuildLockFile overwrites an existing lock file with new JSON metadata.
// The caller must already hold the lock (i.e. have created it via acquireBuildLockFile).
func overwriteBuildLockFile(path string, info BuildLockInfo) error {
	return producer.Overwrite(path, info)
}

// readBuildLockFile reads and parses a lock file at the given path.
func readBuildLockFile(path string) (BuildLockInfo, error) {
	return producer.Read(path)
}

// isBuildLockStale returns whether the lock at path is stale, the job's current status, and any
// uncertainty error. Returns (true, Unknown, nil) when definitely stale, (false, status, nil)
// when definitely alive, or (false, Unknown, err) when the state cannot be verified.
func isBuildLockStale(path string, info BuildLockInfo) (stale bool, status model.JobState, err error) {
	return producer.IsStale(path, info)
}

// containDir returns the host directory that backs an isolated build's /tmp and home, created if missing.
//   - It sits in the producer's workspace, so cleaning the workspace removes it.
func (b *BuildObject) containDir() (string, error) {
	dir := filepath.Join(b.ws.Root, "contain")
	if err := utils.MkdirAllShared(dir); err != nil {
		return "", fmt.Errorf("failed to create %s: %w", dir, err)
	}
	return dir, nil
}

// readOnlyBind binds a host path at the same path inside the container, read-only.
func readOnlyBind(path string) string { return path + ":" + path + ":ro" }

// emptyTmpDir returns an empty host directory, writable by everyone with the sticky bit, to stand in for /tmp in a definition build.
func (b *BuildObject) emptyTmpDir() (string, error) {
	dir := filepath.Join(b.ws.Root, "tmp")
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return "", fmt.Errorf("failed to create %s: %w", dir, err)
	}
	if err := os.Chmod(dir, os.ModeSticky|0o777); err != nil {
		return "", fmt.Errorf("failed to prepare %s: %w", dir, err)
	}
	return dir, nil
}

// MicromambaDir and MicromambaBin are where a build container sees micromamba.
// Only the binary is bound, read-only. The rest of the toolchain runs on the host.
const (
	MicromambaDir = config.ContainerRoot + "/bin"
	MicromambaBin = MicromambaDir + "/micromamba"
)

// micromambaBind binds the self-provisioned micromamba at MicromambaBin, read-only.
// ok is false when none is provisioned.
func micromambaBind() (bind string, ok bool) {
	host, ok := libexec.MicromambaPath()
	if !ok {
		return "", false
	}
	return host + ":" + MicromambaBin + ":ro", true
}
