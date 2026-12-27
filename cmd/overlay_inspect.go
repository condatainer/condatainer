package cmd

import (
	"fmt"

	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var overlayInspectCmd = &cobra.Command{
	Use:   "inspect [flags] <overlay.img>",
	Short: "Show the space, files and owner of an environment overlay",
	Long: `Show the space, files and owner of an environment overlay.

- Inode usage is the number of files in it, out of the most it can hold.
- For a .sqf file or an installed overlay, use ` + "`condatainer inspect`" + `.`,
	Example:      `  condatainer overlay inspect env.img`,
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,

	ValidArgsFunction: completeFileArgs(imgExts),

	RunE: func(cmd *cobra.Command, args []string) error {
		if !utils.IsImg(args[0]) {
			return fmt.Errorf("%s is not an environment overlay (.img); use `condatainer inspect` for other overlays", args[0])
		}
		return runInspect(cmd, args)
	},
}
