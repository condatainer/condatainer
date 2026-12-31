package build

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/procgroup"
	execpkg "github.com/condatainer/condatainer/internal/runtime/exec"
	"github.com/condatainer/condatainer/internal/toolpath"
	"github.com/condatainer/condatainer/internal/utils"
)

// createSquashfs packs sourceDir (and metaDir, if any) into targetPath with mksquashfs, run directly on the host — no container, no Apptainer.
//   - Every source is a plain host path (a sandbox or the payload directory). isData picks the data block size over the general one.
//   - The caller must Cleanup(true) on an error.
func createSquashfs(ctx context.Context, b *BuildObject, isData bool, sourceDir, metaDir, targetPath string) error {
	if absTarget, err := filepath.Abs(targetPath); err == nil {
		targetPath = absTarget
	}

	mksquashfsBin, err := toolpath.Resolve("mksquashfs")
	if err != nil {
		return err
	}
	b.captureMksquashfsVersion(ctx, mksquashfsBin)

	ncpus := b.effectiveNcpus()
	compressArgs := CompressArgs()
	blockSize := BlockSize()
	if isData {
		blockSize = DataBlockSize()
	}

	log := logging.FromContext(ctx)
	io := execpkg.IOFromContext(ctx)

	if err := b.stagePayloadKey(ctx, sourceDir, metaDir); err != nil {
		return err
	}

	sources, keepAsDirectory := packSources(b, sourceDir, metaDir)
	log.Debug("creating SquashFS", "name", b.spec.Image.Name, "sources", sources, "target", targetPath)
	log.Info("Packing " + b.Label())
	script := squashfsScript(mksquashfsBin, sources, targetPath, ncpus, b.packMemoryMB(), blockSize, compressArgs, keepAsDirectory)
	if err := utils.CreateFileEmpty(targetPath); err != nil {
		return fmt.Errorf("cannot create %s: %w", targetPath, err)
	}
	stopFlush := flushWhilePacking(targetPath)
	runErr := runHostScript(ctx, script, io)
	stopFlush()

	if runErr != nil {
		if interrupted(runErr) {
			return ErrBuildCancelled
		}
		return stepFailed("packing the overlay", runErr)
	}

	return nil
}

// mksquashfs's cache is a quarter of the build's memory, and never below a floor it can work with.
const (
	packMemDivisor = 4
	packMemMinMB   = 512
)

// packMemoryMB is the cache size handed to mksquashfs: a quarter of the build's memory, at least 512 MB.
//   - mksquashfs sizes its cache from the host's RAM, not the job's limit, so an uncapped run can outgrow the job.
//   - 0 means the memory is unknown and mksquashfs keeps its own default.
func (b *BuildObject) packMemoryMB() int {
	return packCacheMB(EffectiveResourceSpec(b.scriptSpecs).GetMemPerNodeMB())
}

// PackLimits are the CPUs and the mksquashfs cache size, in MB, of a pack that is not a build: those of the job, else the build settings.
func PackLimits() (cpus, memMB int) {
	rs := EffectiveResourceSpec(nil)
	return rs.CpusPerRank * max(rs.RanksPerNode, 1), packCacheMB(rs.GetMemPerNodeMB())
}

func packCacheMB(jobMB int64) int {
	if jobMB <= 0 {
		return 0
	}
	return int(max(jobMB/packMemDivisor, packMemMinMB))
}

// flushInterval is how often a growing image is flushed to storage while it is packed.
const flushInterval = 2 * time.Second

// flushWhilePacking flushes the file at path to storage every flushInterval until the returned stop is called.
//   - A shared file system holds unwritten pages in the job's memory, and a pack writes faster than it drains them.
//   - A path that does not exist yet is skipped.
func flushWhilePacking(path string) (stop func()) {
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		tick := time.NewTicker(flushInterval)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				if f, err := os.Open(path); err == nil {
					_ = f.Sync()
					_ = f.Close()
				}
			}
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}

// packSources decides mksquashfs's source list, and whether a lone source
// keeps its own directory name in the archive, for the workspace's mode.
func packSources(b *BuildObject, sourceDir, metaDir string) (sources []string, keepAsDirectory bool) {
	if b.ws.UsesSandbox() {
		// The sandbox is the container root apptainer wrote: its own contents
		// belong at the archive root, dotfiles and all, not nested under the
		// directory's name.
		return []string{b.ws.Sandbox}, false
	}
	sources = []string{sourceDir}
	if metaDir != "" {
		// A host path already named .cnt (staged by stageMetadata), so it is
		// its own source — mksquashfs names an archive root after a source's
		// basename and cannot rename one.
		sources = append(sources, metaDir)
	}
	return sources, true
}

// runHostScript runs script with /bin/bash directly on the host, wiring the
// caller's own IO — no container involved. A cancel also stops what the script started.
func runHostScript(ctx context.Context, script string, io execpkg.IO) error {
	cmd := exec.CommandContext(ctx, "/bin/bash", "-c", script)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = io.Stdin, io.Stdout, io.Stderr
	return procgroup.RunStep(cmd)
}

// squashfsScript renders the mksquashfs invocation. mksquashfsBin is already resolved
// (toolpath.Resolve, in createSquashfs), so packing never triggers a libexec download.
//
//   - memMB caps mksquashfs's cache with -mem; 0 leaves it at the default.
//   - keepAsDirectory only affects a lone source: it keeps that directory instead of
//     unwrapping it into the archive root. A sandbox turns it off, so its contents sit
//     at the root, dotfiles included.
//   - -no-xattrs: nothing reads them back, and shared filesystems hand mksquashfs
//     attributes it cannot store and unsquashfs ones it cannot restore unprivileged.
//   - -quiet hides the final statistics and keeps the progress bar, the useful output.
//   - -noappend writes over the empty file the caller made, whose permissions it keeps.
//   - Quiet mode adds -no-progress.
func squashfsScript(mksquashfsBin string, sources []string, targetPath string, ncpus, memMB int, blockSize, compressArgs string, keepAsDirectory bool) string {
	keep := ""
	if keepAsDirectory {
		keep = "-keep-as-directory "
	}
	mem := ""
	if memMB > 0 {
		mem = fmt.Sprintf("-mem %dM ", memMB)
	}
	progress := ""
	if utils.QuietMode {
		progress = "-no-progress "
	}
	return fmt.Sprintf(`
trap 'exit 130' INT TERM
%s %s %s -noappend -processors %d %s-b %s %s-all-root -no-xattrs -quiet %s%s
`, utils.ShellWord(mksquashfsBin), utils.ShellWords(sources), utils.ShellWord(targetPath), ncpus, mem, blockSize, keep, progress, compressArgs)
}
