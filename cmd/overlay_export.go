package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var exportCmd = &cobra.Command{
	Use:   "export [flags] <overlay>",
	Short: "Export the package list of a Conda overlay",
	Long: `Export the package list of an overlay's Conda environment.

- Takes an environment overlay, or a module overlay built with Conda.
- The list has the packages from Conda and from pip.
- With packages from pip, the explicit list (-e) is only for condatainer.
  Give conda and micromamba the environment.yml.
- Files outside /cnt_env are not exported. Use ` + "`overlay freeze`" + ` to keep them.
- Output goes to stdout. --prefix writes <prefix>.yml (.txt with --explicit).`,
	Example: `  condatainer overlay export ./env.img           # environment.yml on stdout
  condatainer overlay export ./env.img --from-history
  condatainer overlay export ./env.img -e        # Explicit spec (.txt)
  condatainer overlay export ./env.img -p ./env  # Write ./env.yml
  condatainer overlay export samtools/1.22 -e`,
	Args:              cobra.ExactArgs(1),
	SilenceUsage:      true,
	ValidArgsFunction: completeOverlayArg,
	RunE:              runExportOverlay,
}

func init() {
	// Keep registration order so --prefix leads, ahead of the Conda-only flags,
	// instead of cobra's alphabetical sort.
	exportCmd.Flags().SortFlags = false
	exportCmd.Flags().StringP("prefix", "p", "", "Write <prefix>.yml, or <prefix>.txt with -e")
	addExportFormatFlags(exportCmd)
}

// addExportFormatFlags declares the flags that exportFormatOf reads.
func addExportFormatFlags(cmd *cobra.Command) {
	cmd.Flags().BoolP("explicit", "e", false, "Write an explicit spec, the exact list of package files")
	cmd.Flags().Bool("no-md5", false, "Leave out the checksums of an explicit spec")
	cmd.Flags().Bool("no-build", false, "Leave out the build strings")
	cmd.Flags().Bool("no-builds", false, "Same as --no-build")
	cmd.Flags().Bool("channel-subdir", false, "Add the channel and platform to each package")
	cmd.Flags().Bool("from-history", false, "Only the packages you asked for, not their dependencies")
}

func exportFormatOf(cmd *cobra.Command) exportFormat {
	ResolveFlagAlias(cmd, "no-build", "no-builds")
	var format exportFormat
	format.explicit, _ = cmd.Flags().GetBool("explicit")
	format.noChecksums, _ = cmd.Flags().GetBool("no-md5")
	format.noBuilds, _ = cmd.Flags().GetBool("no-build")
	format.channelSubdir, _ = cmd.Flags().GetBool("channel-subdir")
	format.fromHistory, _ = cmd.Flags().GetBool("from-history")
	return format
}

// resolveOverlayArg resolves an overlay argument to an absolute path: an installed
// overlay by name (as `exec -o` resolves it), else a file or directory path.
func resolveOverlayArg(arg string) (string, error) {
	return installedOverlayFile(context.Background(), arg)
}

// writeExport writes a finished export to path, or to stdout when path is empty.
func writeExport(path string, export []byte) error {
	if path == "" {
		_, err := os.Stdout.Write(export)
		return err
	}
	f, err := utils.CreateFileWritable(path)
	if err != nil {
		return fmt.Errorf("failed to create %s: %w", path, err)
	}
	_, err = f.Write(export)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}
	return nil
}

// exportPath is <prefix><ext>, or prefix itself when it already ends in ext.
// A prefix with no file name before ext, such as ./ or .yml, is refused.
func exportPath(prefix, ext string) (string, error) {
	path := prefix
	if !strings.HasSuffix(path, ext) {
		path += ext
	}
	if strings.HasSuffix(prefix, "/") || filepath.Base(path) == ext {
		return "", fmt.Errorf("--prefix %s has no file name before %s", prefix, ext)
	}
	return path, nil
}

// exportSource is what an export is made from.
type exportSource struct {
	path   string
	prefix string   // where the environment is inside the container
	layers []string // the images it is read from, the lowest first
	// recorded is the build's own manifest, for a module built with Conda.
	recorded *meta.Manifest
}

// findExportSource says where the environment of an overlay is. An overlay that was not built with Conda is refused, since a list of it would be only a part.
func findExportSource(path string) (exportSource, error) {
	src := exportSource{path: path, prefix: container.EnvPrefix, layers: []string{path}}
	if !utils.IsSqf(path) && !utils.IsImg(path) {
		return src, fmt.Errorf("%s is not an overlay (.img or .sqf)", path)
	}
	if utils.IsImg(path) {
		if err := requireWritableOverlay(path); err != nil {
			return src, err
		}
		// Reading does not trip Apptainer's ext3 lock, so probe it: a container that is writing would leave the list half old.
		if err := image.CheckAvailable(path, false); err != nil {
			return src, err
		}
		if lookup := container.LookupSnapshot(path); lookup.Path != "" {
			src.layers = []string{lookup.Path, path}
		}
		return src, nil
	}
	if err := utils.CheckFile(path); err != nil {
		return src, fmt.Errorf("%s %w", path, err)
	}
	manifest, err := meta.ReadManifest(path)
	if err != nil {
		return src, err
	}
	switch manifest.BuildType {
	case meta.BuildTypeSnapshot:
	case meta.BuildTypeConda:
		src.prefix, src.recorded = meta.Prefix(manifest.Name, manifest.Type), &manifest
	default:
		return src, fmt.Errorf("%s was not built with Conda, so it has no package list to export", manifest.Name)
	}
	return src, nil
}

// exportFormat is what the flags ask for.
type exportFormat struct {
	explicit, noChecksums, noBuilds, channelSubdir, fromHistory bool
}

// write returns the list of env in the requested form, which finish completes.
func (format exportFormat) write(env *conda.EnvironmentRecord) ([]byte, error) {
	if format.explicit {
		return env.Explicit()
	}
	opts := conda.EnvironmentOptions{Builds: !format.noBuilds, Subdirs: format.channelSubdir}
	if format.fromHistory {
		opts.Specs = env.Specs
	}
	return env.Environment(env.Priority, opts)
}

// finish gives a list the form that a person gets.
func (format exportFormat) finish(list []byte) []byte {
	if !format.explicit {
		return list
	}
	if format.noChecksums {
		list = conda.WithoutChecksums(list)
	}
	return conda.ForExport(list)
}

// write returns the list of the environment.
//   - A module keeps the lists of its build, which are given as they are. They leave out the history and the platforms, which are read from its files.
func (src exportSource) write(ctx context.Context, format exportFormat) ([]byte, error) {
	var list []byte
	if src.recorded != nil {
		name := conda.EnvironmentFileName
		if format.explicit {
			name = conda.ExplicitFileName
		}
		if format.explicit || !format.channelSubdir && !format.fromHistory {
			list = image.ReadFile(src.path, "/"+meta.DirName+"/"+name)
		}
	}
	if list == nil {
		env, err := conda.ReadImageEnvironment(ctx, src.prefix, src.layers...)
		if err != nil {
			return nil, err
		}
		if src.recorded != nil {
			format.noBuilds, env.Priority = true, src.recorded.Build.Channels
		}
		if list, err = format.write(env); err != nil {
			return nil, err
		}
	}
	return format.finish(list), nil
}

// runExportOverlay lists the packages of an overlay's Conda environment, read from its files without a container.
func runExportOverlay(cmd *cobra.Command, args []string) error {
	overlayPath, err := resolveOverlayArg(args[0])
	if err != nil {
		return err
	}
	src, err := findExportSource(overlayPath)
	if err != nil {
		return err
	}

	prefix, _ := cmd.Flags().GetString("prefix")
	format := exportFormatOf(cmd)

	// Extension follows the export format: an explicit spec (.txt) or YAML.
	ext := ".yml"
	if format.explicit {
		ext = ".txt"
	}
	outPath, dest := "", "stdout"
	if prefix != "" {
		if outPath, err = exportPath(prefix, ext); err != nil {
			return err
		}
		dest = outPath
	}

	// Written only once the export is complete, so a failed one leaves an existing file alone.
	list, err := src.write(cmd.Context(), format)
	if errors.Is(err, conda.ErrNoCondaMeta) {
		return fmt.Errorf("overlay %s does not contain a conda environment at %s (missing conda-meta)", overlayPath, src.prefix)
	}
	if err != nil {
		return fmt.Errorf("failed to export environment: %w", err)
	}

	if src.recorded == nil {
		warnOutsideEnv(overlayPath)
	}
	// Announce the destination unless it is already visible: writing to a live
	// terminal (no --prefix, stdout not redirected) shows the export directly.
	if prefix != "" || !utils.IsInteractiveShell() {
		utils.PrintMessage("Exporting conda environment from %s to %s", src.prefix, dest)
	}
	return writeExport(outPath, list)
}

// warnOutsideEnv warns about files that the list does not cover. It goes to stderr, so the export on stdout is untouched.
func warnOutsideEnv(overlayPath string) {
	names, err := image.TopLevel(overlayPath)
	if err != nil {
		return
	}
	outside := entriesOutsideEnv(names)
	if len(outside) == 0 {
		return
	}
	keep := ""
	if utils.IsImg(overlayPath) {
		keep = " `condatainer overlay freeze` keeps everything."
	}
	utils.PrintWarning("%s also holds files outside %s (%s); the export covers only the Conda environment.%s",
		filepath.Base(overlayPath), container.EnvPrefix, strings.Join(outside, ", "), keep)
}
