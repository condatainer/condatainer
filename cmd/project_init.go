package cmd

import (
	"cmp"
	"fmt"
	"path/filepath"

	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/project/orchestrate"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

func newProjectInitCmd() *cobra.Command {
	var named string
	cmd := &cobra.Command{
		Use:   "init [dir]",
		Short: "Create a project",
		Long: `Make dir, or the current directory, a project. A missing dir is created.

- Creates cnt-lock/ and pins the default distro's base as the project's root.
- ` + "`project lock`" + ` pins what the scripts declare.`,
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("project") {
				return fmt.Errorf("give the folder as an argument: `condatainer project init %s`", named)
			}
			return runProjectInit(cmd, args)
		},
	}
	// It shadows the group's --project, which names a project that exists, so help does not list it.
	cmd.Flags().StringVar(&named, "project", "", "")
	_ = cmd.Flags().MarkHidden("project")
	return cmd
}

func runProjectInit(cmd *cobra.Command, args []string) error {
	dir := "."
	if len(args) > 0 {
		dir = args[0]
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if err := utils.MkdirAllShared(root); err != nil {
		return err
	}
	if _, err := lock.RootAt(root); err == nil {
		return fmt.Errorf("%s is already a project", root)
	}
	above, aboveErr := lock.RootAbove(filepath.Dir(root))

	// A base that cannot be pinned leaves the project made, and is returned.
	base, baseErr := orchestrate.Init(cmd.Context(), root)
	if _, err := lock.RootAt(root); err != nil {
		return cmp.Or(baseErr, err)
	}
	utils.PrintSuccess("New project: %s", root)
	if base != nil {
		utils.PrintMessage("  %s → %s@%s", utils.StyleName("base"), base.Name, identityPrefix(base.Identity.Digest()))
	}
	if aboveErr == nil {
		utils.PrintWarning("It is inside the project at %s, which commands in the new one do not use.", above)
	}
	return baseErr
}
