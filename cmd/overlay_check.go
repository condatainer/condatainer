package cmd

import (
	"context"
	"errors"
	"fmt"

	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/image/ext3"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var overlayCheckCmd = &cobra.Command{
	Use:     "check [flags] <overlay.img>",
	Aliases: []string{"fscheck", "fsck"},
	Short:   "Check an environment overlay for errors and repair them",
	Long: `Check an environment overlay for errors and repair them.

- It makes only the repairs that lose nothing.
- It does not look inside an overlay that is marked clean, unless you use -f.
- --repair fixes every error, which can lose files. Copy the overlay first.
- Stop every container that uses the overlay first.`,
	Example: `  condatainer overlay check env.img
  condatainer overlay check env.img -f        # Look at everything
  condatainer overlay check env.img --repair  # When the check asks for it`,
	Args: cobra.ExactArgs(1),

	// Enable Smart Tab Completion for .img files
	ValidArgsFunction: completeImages,

	Run: func(cmd *cobra.Command, args []string) {
		path := args[0]
		force, _ := cmd.Flags().GetBool("force")

		if repair, _ := cmd.Flags().GetBool("repair"); repair {
			if err := repairOverlay(cmd.Context(), path); err != nil {
				ExitWithError("%v", err)
			}
			return
		}
		if err := requireWritableOverlay(path); err != nil {
			ExitWithError("%v", err)
		}
		utils.PrintMessage("Checking %s", path)
		repaired, err := ext3.CheckIntegrity(cmd.Context(), path, force)
		switch {
		case err != nil:
			ExitWithError("%v", err)
		case repaired:
			utils.PrintSuccess("Found errors in %s and repaired them", path)
		case force:
			utils.PrintSuccess("%s is clean", path)
		default:
			utils.PrintSuccess("%s is marked clean. Use -f to check everything.", path)
		}
	},
}

func init() {
	overlayCheckCmd.Flags().BoolP("force", "f", false, "Check everything, even if the overlay is marked clean")
	overlayCheckCmd.Flags().Bool("repair", false, "Repair all errors, which can lose files")
}

// repairOverlay runs the full repair and says what it could not keep.
//   - A file with no readable format is let through, since its header may be what is damaged.
func repairOverlay(ctx context.Context, path string) error {
	if _, err := ext3.Format(path); !utils.IsImg(path) || !errors.Is(err, ext3.ErrNotExt3) {
		if err := requireWritableOverlay(path); err != nil {
			return err
		}
	}
	res, err := ext3.Repair(ctx, path)
	if err != nil {
		return err
	}
	if res.Lost > 0 {
		utils.PrintWarning("Moved %d %s with no folder to lost+found inside the overlay, which a container does not show",
			res.Lost, plural("item", res.Lost))
	}
	switch {
	case res.Unusable:
		return fmt.Errorf("%s was repaired, but its files are lost, so a container cannot use it", path)
	case !res.Repaired:
		utils.PrintSuccess("%s is clean", path)
		return nil
	}
	utils.PrintSuccess("Found errors in %s and repaired them", path)
	if res.Lost > 0 && !image.PathExists(path, container.EnvPrefix+"/conda-meta") {
		utils.PrintWarning("%s holds no Conda environment", path)
	}
	return nil
}
