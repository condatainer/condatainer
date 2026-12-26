package cmd

import (
	"fmt"

	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var infoCmd = &cobra.Command{
	Use:   "info [flags] <overlay.img>",
	Short: "Show the space, files and owner of an environment overlay",
	Long: `Show the space, files and owner of an environment overlay.

- Inode usage is the number of files in it, out of the most it can hold.
- For a .sqf file or an installed overlay, use ` + "`condatainer info`" + `.`,
	Example:      `  condatainer overlay info env.img`,
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,

	// Enable Smart Tab Completion for .img files
	ValidArgsFunction: completeImages,

	RunE: func(cmd *cobra.Command, args []string) error {
		if !utils.IsImg(args[0]) {
			return fmt.Errorf("%s is not an environment overlay (.img); use `condatainer info` for other overlays", args[0])
		}
		return runInfoOverlay(cmd, args)
	},
}
