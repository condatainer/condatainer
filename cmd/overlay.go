package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/image/ext3"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

// overlayCmd is the parent command for overlay management
var overlayCmd = &cobra.Command{
	Use:   "overlay",
	Short: "Create and manage environment overlays",
	Long: `Create and manage environment overlays.

- An environment overlay is one .img file whose contents you can change.
- It holds a Conda environment and any other files you add.
- ` + "`overlay freeze`" + ` packs one into a read-only snapshot, a .sqf file.`,
}

func init() {
	rootCmd.AddCommand(overlayCmd)
	overlayCmd.AddCommand(overlayCreateCmd, resizeCmd, infoCmd, overlayCheckCmd, chownCmd, exportCmd,
		overlayFreezeCmd, overlayUnfreezeCmd)
}

// sparseUsage describes --sparse, for each command that makes or resizes an overlay.
const sparseUsage = "Do not reserve the space now; the file grows as it fills"

// registerOverlayCreateFlags registers the full flag set for creating an overlay.
func registerOverlayCreateFlags(cmd *cobra.Command) {
	cmd.Flags().StringP("size", "s", ext3.DefaultSize, "Size; a bare number is GiB")
	profile := "balanced"
	choiceFlag(cmd, &profile, "profile", "p", ext3.Profiles, "Tune for the size of the files", "")
	cmd.Flags().Bool("fakeroot", false, "Give the overlay to root, for use with --fakeroot")
	cmd.Flags().BoolP("sparse", "S", false, sparseUsage)
	cmd.Flags().StringP("file", "f", "", "Install from an environment file (.yml, .yaml) or an explicit spec (.txt)")

	cmd.RegisterFlagCompletionFunc("file", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return nil, cobra.ShellCompDirectiveFilterFileExt
	}) //nolint:errcheck
}

// completeImages tells the shell to suggest ext3 overlay files (.img, .ext3).
func completeImages(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	return []string{"img", "ext3"}, cobra.ShellCompDirectiveFilterFileExt
}

// requireWritableOverlay refuses a file that is not an environment overlay, by its name and then by its format.
func requireWritableOverlay(path string) error {
	if !utils.IsImg(path) {
		return fmt.Errorf("%s is not an environment overlay (.img)", path)
	}
	if err := utils.CheckFile(path); err != nil {
		return fmt.Errorf("%s %w", path, err)
	}
	if err := ext3.CheckFormat(path); err != nil {
		return fmt.Errorf("%s %w", path, err)
	}
	return nil
}

// displayPath is p relative to cwd when possible, so a message about a plain
// "env.img" typed on the command line doesn't balloon into a long absolute
// path — matches the display convention in checkDeps.
func displayPath(p string) string {
	if cwd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(cwd, p); err == nil && !strings.HasPrefix(rel, "..") {
			return rel
		}
	}
	return p
}

// resolveOverlayPath turns a path typed for an environment overlay into the absolute path it names.
//   - A path ending in .img or .ext3 is kept. One with no extension gets defaultExt. Any other extension is refused.
//   - A path that is empty or ends in a separator names no file.
//   - An existing file or directory at the path is refused.
//   - The folder it sits in need not exist: makeOverlayParent creates it.
func resolveOverlayPath(name, defaultExt string) (string, error) {
	if name == "" || strings.HasSuffix(name, string(filepath.Separator)) {
		return "", errors.New("give the overlay a path, ending in .img or .ext3 or with no extension")
	}
	if !utils.IsImg(name) {
		if strings.Contains(filepath.Base(name), ".") {
			return "", fmt.Errorf("%s is not an environment overlay path; it ends in .img or .ext3, or has no extension", name)
		}
		name += defaultExt
	}
	abs, err := filepath.Abs(name)
	if err != nil {
		return "", err
	}
	if utils.FileExists(abs) || utils.DirExists(abs) {
		return "", fmt.Errorf("%s already exists", displayPath(abs))
	}
	return abs, nil
}

// makeOverlayParent creates the folder that holds the overlay at path.
//   - undo removes the folders it created, for a command that fails later. One that holds something stays.
func makeOverlayParent(path string) (undo func(), err error) {
	var created []string // deepest first
	for dir := filepath.Dir(path); !utils.DirExists(dir) && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		created = append(created, dir)
	}
	undo = func() {
		for _, dir := range created {
			if os.Remove(dir) != nil {
				return
			}
		}
	}
	if err := utils.MkdirAllShared(filepath.Dir(path)); err != nil {
		undo()
		return nil, err
	}
	return undo, nil
}

// refusePairing refuses an overlay that would load together with snapshot, for an overlay that holds everything the snapshot holds.
func refusePairing(path, snapshot string) error {
	if container.PairsWith(path, snapshot) {
		return fmt.Errorf("%s would pair with %s and load on top of it; choose another path", displayPath(path), displayPath(snapshot))
	}
	return nil
}
