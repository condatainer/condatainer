package cmd

import (
	"fmt"
	"io"

	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

func newProjectStoreListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List the overlays installed inside the project",
		Long: `List every overlay installed inside the project.

PINNED says whether the project needs it:
  yes         a pin names it
  equivalent  a pin uses it in place of the build it names
  no          nothing uses it

REGISTRY is yes when the lock records a registry to download it from.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			root, err := projectRoot(true)
			if err != nil {
				return err
			}
			l, err := lock.Load(root)
			if err != nil {
				return err
			}
			verified, _ := lock.Verify(root, l)
			builds, issues := project.KeptBuilds(root, l, verified, nil)
			if len(builds) == 0 && len(issues) == 0 {
				utils.PrintMessage("This project keeps no overlays.")
				return nil
			}
			writeKeptBuilds(cmd.OutOrStdout(), builds)
			for _, issue := range issues {
				utils.PrintWarning("%s cannot be verified: %s", issue.Path, issue.Error)
			}
			return nil
		},
	}
}

// writeKeptBuilds writes one row per build.
func writeKeptBuilds(w io.Writer, builds []project.KeptBuild) {
	if len(builds) == 0 {
		return
	}
	width := len(storeListHeader)
	for _, build := range builds {
		width = max(width, len(keptAddress(build)))
	}
	fmt.Fprintf(w, "%-*s  %-10s  %s\n", width, storeListHeader, "PINNED", "REGISTRY")
	for _, build := range builds {
		pinned := "no"
		switch build.Use {
		case project.UsePinned:
			pinned = "yes"
		case project.UseStandIn:
			pinned = string(project.UseStandIn)
		}
		recorded := "no"
		if build.Recorded {
			recorded = "yes"
		}
		fmt.Fprintf(w, "%-*s  %-10s  %s\n", width, keptAddress(build), pinned, recorded)
	}
}
