package cmd

import (
	"errors"
	"os"

	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/image/ext3"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var chownCmd = &cobra.Command{
	Use:   "chown [flags] <overlay.img>",
	Short: "Change the owner of the files in an environment overlay",
	Long: `Change the owner of the files in an environment overlay.

- By default, every file in it becomes yours.
- --root gives them to root, for use with --fakeroot.
- -p changes only that path and everything under it.`,
	Example: `  condatainer overlay chown env.img         # Every file becomes yours
  condatainer overlay chown env.img --root
  condatainer overlay chown env.img -u 1001 -g 1001
  condatainer overlay chown env.img -p /cnt_env -p /data`,
	Args: cobra.ExactArgs(1),

	// Enable Smart Tab Completion for .img files
	ValidArgsFunction: completeImages,

	SilenceUsage: true,
	RunE:         runOverlayChown,
}

func runOverlayChown(cmd *cobra.Command, args []string) error {
	path := args[0]
	uid, _ := cmd.Flags().GetInt("uid")
	gid, _ := cmd.Flags().GetInt("gid")
	inside, _ := cmd.Flags().GetStringArray("path")
	if root, _ := cmd.Flags().GetBool("root"); root {
		uid, gid = 0, 0
	}
	if uid < 0 || gid < 0 {
		return errors.New("a user or group ID cannot be negative")
	}
	if err := requireWritableOverlay(path); err != nil {
		return err
	}

	lock, err := image.AcquireLock(path, true)
	if err != nil {
		return err
	}
	defer lock.Close()

	n, err := ext3.ChownRecursively(cmd.Context(), path, uid, gid, inside...)
	if err != nil {
		return err
	}
	utils.PrintSuccess("Set the owner of %d %s in %s to %d:%d", n, plural("file", n), path, uid, gid)
	return nil
}

func init() {
	chownCmd.Flags().IntP("uid", "u", os.Getuid(), "User ID to set (default: yours)")
	chownCmd.Flags().IntP("gid", "g", os.Getgid(), "Group ID to set (default: yours)")
	// The ID of whoever runs the help is no fixed default to show.
	chownCmd.Flags().Lookup("uid").DefValue = "0"
	chownCmd.Flags().Lookup("gid").DefValue = "0"
	chownCmd.Flags().Bool("root", false, "Give the files to root; overrides -u and -g")
	chownCmd.Flags().StringArrayP("path", "p", []string{"/"}, "Path inside the overlay (repeatable)")
}
