package cmd

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/runtime/usage"
	"github.com/condatainer/condatainer/internal/utils"
)

// fromArchive reports whether --from source names an archive or a program: an http or https link, or a file that is not a build file.
//   - Any other scheme:// is an image, as docker:// is.
func fromArchive(source string) bool {
	if scheme, _, ok := strings.Cut(source, "://"); ok {
		return scheme == "http" || scheme == "https"
	}
	return !isExternalBuildFile(source) && !isForeignRoot(source)
}

// checkFromFlags refuses the arguments and flags --from does not take, and --bin where nothing is unpacked.
func checkFromFlags(args []string) error {
	switch {
	case createFrom == "" && len(createBin) > 0:
		return errors.New("--bin needs --from with an archive")
	case createFrom == "":
		return nil
	case len(args) > 0:
		return fmt.Errorf("--from builds one overlay and takes no packages: %s", strings.Join(args, " "))
	case !fromArchive(createFrom) && len(createBin) > 0:
		return errors.New("--bin works only when --from is an archive")
	case fromArchive(createFrom) && len(createInputs) > 0:
		return errors.New("--input cannot be used when --from is an archive or a program")
	}
	return nil
}

// runCreateFromArchive builds the archive or program at source, a link or a path, into targetPrefix. It exits on failure.
func runCreateFromArchive(ctx context.Context, targetPrefix, source, imagesDir string) {
	if err := createFromArchive(ctx, targetPrefix, source, imagesDir); err != nil {
		if !isCancelled(err) {
			utils.PrintError("%v", err)
		}
		exit(ExitCodeError)
	}
}

// createFromArchive is runCreateFromArchive with its failure returned, so the download is removed before the command exits.
//   - A dry run and an overlay that is installed read nothing and download nothing.
func createFromArchive(ctx context.Context, targetPrefix, source, imagesDir string) error {
	if err := build.CheckArchive(source); err != nil {
		return err
	}
	name := module.Normalize(filepath.Base(targetPrefix))
	if createName != "" {
		name = normalizedTargetName()
	}
	target := targetPrefix + ".sqf"
	step := build.PlannedStep{Name: name, Type: artifact.TypeApp, Arch: meta.NativeArch(), Path: target}
	if !createUpdate && !createStore {
		if path := installedAt(name, target); path != "" {
			step = installedStep(name, path)
		}
	}
	if createDryRun {
		reportCreatePlan([]build.PlannedStep{step})
		return nil
	}
	showPlan([]build.PlannedStep{step})
	if step.Installed {
		return nil
	}

	app, err := build.OpenArchive(ctx, source, name, createBin)
	if err != nil {
		return err
	}
	defer app.Close()
	ctx = app.Context(ctx)
	bo, err := build.FromExternalSource(ctx, targetPrefix, app.Recipe, false, imagesDir, createUpdate, sourceBuildOptions()...)
	if err != nil {
		return err
	}
	applyStoreOverflow(bo)
	usage.Worked()
	if err := inPrefixFolder(func() error { return bo.Build(ctx, false) }); err != nil {
		return fmt.Errorf("build failed: %w", err)
	}
	printBuilt(1)
	printPrograms(name, app.Programs, app.Renamed)
	return nil
}

// printPrograms says which programs the overlay called name has on PATH, and that one was renamed.
func printPrograms(name string, programs []string, renamed string) {
	if len(programs) == 0 {
		return
	}
	utils.PrintMessage("Programs in %s: %s", name, strings.Join(programs, ", "))
	if renamed != "" {
		utils.PrintNote("%s is renamed to %s", renamed, programs[0])
	}
}

// installedAt is the overlay a build of name into target would find in place: target itself, or with --name one in any images directory. It is empty when there is none.
func installedAt(name, target string) string {
	if utils.FileExists(target) {
		return target
	}
	if createPrefix != "" {
		return ""
	}
	scan, _ := image.ScanOverlays(image.ScanOptions{})
	return image.FirstPaths(scan)[name]
}
