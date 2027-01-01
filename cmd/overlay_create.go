package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/image/ext3"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/runtime/exec"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
	"github.com/spf13/cobra"
)

var overlayCreateCmd = &cobra.Command{
	Use:   "create [flags] [path] [-- packages...]",
	Short: "Create an environment overlay",
	Long:  overlayCreateHelp,
	Example: `  condatainer overlay create                         # env.img, 10G
  condatainer overlay create data.img -s 50G -p large
  condatainer overlay create -f environment.yml
  condatainer overlay create env.img -- python=3.11  # With Conda packages`,

	Args: onePathBeforeDash,

	Run: runOverlayCreate,
}

// overlayCreateHelp is the help body for 'overlay create'.
const overlayCreateHelp = `Create an environment overlay, one .img file of a fixed size.

- With no path, it is env.img in the current folder.
- Packages after --, or a file given with -f, are installed right away.
- Without them, Conda is set up on the first install.
- ` + "`overlay resize`" + ` changes the size later.

The profile (-p) sets how many files fit in that size:
  small     Many small files, such as Conda packages
  balanced  A mix of small and large files
  large     A few large files, such as genomes`

func init() {
	registerOverlayCreateFlags(overlayCreateCmd)
}

// runOverlayCreate implements 'overlay create'. It resolves the target path, parses the flags registered by
// registerOverlayCreateFlags, then builds the overlay with exec.CreateCondaOverlay.
func runOverlayCreate(cmd *cobra.Command, args []string) {
	// 1. Split args at -- into image path and packages
	var packages []string
	if dashAt := cmd.ArgsLenAtDash(); dashAt >= 0 {
		packages = args[dashAt:]
		args = args[:dashAt]
	}

	// Handle Positional Argument (Image Path)
	path := "env.img"
	if len(args) > 0 {
		path = args[0]
	}

	path, err := resolveOverlayPath(path, ".img")
	if err != nil {
		ExitWithError("%v", err)
	}

	// lookup.Path is always beside path (LookupSnapshot's own invariant), so
	// only its filename is shown — path's directory already covers it.
	if lookup := container.LookupSnapshot(path); lookup.Path != "" {
		utils.PrintMessage("Found paired snapshot %s — %s will autoload it",
			filepath.Base(lookup.Path), displayPath(path))
	}

	// 2. Parse Flags
	sizeStr, _ := cmd.Flags().GetString("size")
	fakeroot, _ := cmd.Flags().GetBool("fakeroot")
	sparse, _ := cmd.Flags().GetBool("sparse")
	profileName, _ := cmd.Flags().GetString("profile")
	envFile, _ := cmd.Flags().GetString("file")

	if envFile != "" && len(packages) > 0 {
		ExitWithError("Cannot use -f/--file and inline packages (--) at the same time.")
	}

	sizeMB64, err := units.ParseSizeInput(sizeStr)
	if err == nil && sizeMB64 == 0 {
		err = fmt.Errorf("a size is required")
	}
	if err != nil {
		ExitWithError("%v", err)
	}
	sizeMB := int(sizeMB64)

	profile, err := ext3.ParseProfile(profileName)
	if err != nil {
		ExitWithError("%v", err)
	}

	uid, gid := os.Getuid(), os.Getgid()
	if fakeroot {
		uid, gid = 0, 0
	}
	opts := &ext3.CreateOptions{
		Path:           path,
		SizeMB:         sizeMB,
		UID:            uid,
		GID:            gid,
		Profile:        profile,
		Sparse:         sparse,
		FilesystemType: "ext3",
	}

	pkgs, binds, err := overlayInitPackages(envFile, packages)
	if err != nil {
		ExitWithError("%v", err)
	}
	if len(pkgs) > 0 {
		// The install runs inside the default root, which exec finds but cannot build.
		if _, err := ensureRootBaseImage(cmd.Context(), nil); err != nil {
			if errors.Is(err, context.Canceled) {
				exit(ExitCodeError) // the build has told it
			}
			ExitWithError("%v", err)
		}
		describeOverlayInit(path, envFile, packages)
	}

	undoParent, err := makeOverlayParent(path)
	if err != nil {
		ExitWithError("%v", err)
	}
	condaIO := exec.IO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}
	if err := exec.CreateCondaOverlay(cmd.Context(), opts, pkgs, binds, "", fakeroot, condaIO); err != nil {
		undoParent()
		if errors.Is(err, context.Canceled) || errors.Is(cmd.Context().Err(), context.Canceled) {
			utils.PrintWarning("Overlay creation cancelled.")
			exit(ExitCodeError)
		}
		switch {
		case errors.Is(err, ext3.ErrTooManyFiles) && profile != ext3.ProfileSmall:
			err = fmt.Errorf("%w; pass --profile small or a larger --size", err)
		case errors.Is(err, ext3.ErrTooManyFiles), errors.Is(err, ext3.ErrTooSmall):
			err = fmt.Errorf("%w; pass a larger --size", err)
		}
		ExitWithError("Failed to create overlay: %v", err)
	}

	utils.PrintSuccess("Created overlay %s", displayPath(path))
}

// onePathBeforeDash allows any number of packages after --, and at most one path before it.
func onePathBeforeDash(cmd *cobra.Command, args []string) error {
	paths := args
	if dashAt := cmd.ArgsLenAtDash(); dashAt >= 0 {
		paths = args[:dashAt]
	}
	if len(paths) > 1 {
		return fmt.Errorf("create takes one path, not %d (%s); packages go after --", len(paths), strings.Join(paths, " "))
	}
	return nil
}

// overlayInitPackages is the install request for a new overlay: the arguments
// for 'condatainer env install', or nil when Conda is set up on first install.
//   - An environment file is checked to exist and to be a Conda file.
//   - It is bound read-only, since its folder can be one the container does not see.
func overlayInitPackages(envFile string, packages []string) (pkgs, binds []string, err error) {
	if envFile == "" {
		return packages, nil, nil
	}
	absEnvFile, err := filepath.Abs(envFile)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get absolute path of environment file: %w", err)
	}
	if err := utils.CheckFile(absEnvFile); err != nil {
		return nil, nil, fmt.Errorf("environment file %s %w", absEnvFile, err)
	}
	if !utils.IsCondaFile(absEnvFile) {
		return nil, nil, fmt.Errorf("environment file must be .yml/.yaml or an explicit spec file (.txt)")
	}
	files := []string{absEnvFile}
	if real, err := filepath.EvalSymlinks(absEnvFile); err == nil && real != absEnvFile {
		files = append(files, real) // a link in a folder the container sees leads there
	}
	for _, file := range files {
		if !strings.ContainsAny(file, ",:") { // a bind cannot carry them
			binds = append(binds, file+":"+file+":ro")
		}
	}
	return []string{"-f", absEnvFile}, binds, nil
}

// describeOverlayInit announces what a new overlay at path will install.
func describeOverlayInit(path, envFile string, packages []string) {
	what := strings.Join(packages, " ")
	if envFile != "" {
		what = displayPath(envFile)
	}
	if container.LookupSnapshot(path).Path != "" {
		utils.PrintMessage("Installing %s on top of the paired snapshot...", what)
		return
	}
	utils.PrintMessage("Initializing conda environment with: %s...", what)
}
