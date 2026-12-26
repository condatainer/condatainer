package cmd

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/libexec"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var (
	updateLibexec bool
	updateForce   bool
)

var updateCmd = &cobra.Command{
	// The second usage line is indented as cobra indents the first.
	Use: `update [flags]
  condatainer update [flags] --libexec [tool[@version]]...`,
	Short: "Refresh recipe and helper caches, or update the toolchain",
	Long: `Refresh the recipe and helper script caches, or update the toolchain.

With --libexec, it installs or updates these tools instead:
- apptainer: Apptainer and the tools it and CondaTainer use.
- micromamba: the standalone micromamba binary.

With no tool named, it does both.
It writes to $CNT_ROOT/libexec, or $CNT_LIBEXEC when set.
Set GITHUB_TOKEN for a higher GitHub request limit.`,
	Example: `  condatainer update                          # Refresh recipes and helpers
  condatainer update --libexec                # Apptainer and micromamba
  condatainer update --libexec apptainer      # Apptainer only
  condatainer update --libexec apptainer@1.5.4
  condatainer update --libexec apptainer@1.5  # The newest 1.5.x`,
	Args: func(cmd *cobra.Command, args []string) error {
		if len(args) > 0 && !updateLibexec {
			return fmt.Errorf("tools can only be named with --libexec")
		}
		if updateForce && !updateLibexec {
			return fmt.Errorf("--force only works with --libexec")
		}
		return nil
	},
	SilenceUsage: true,
	RunE:         runUpdate,
}

// errLibexecInContainer is why --libexec does nothing inside a container.
var errLibexecInContainer = errors.New("--libexec must be run on the host, not inside a container")

// errNoSourceRefreshed is an update that fetched nothing. The warnings before it say why.
var errNoSourceRefreshed = errors.New("no source could be refreshed")

func init() {
	rootCmd.AddCommand(updateCmd)
	updateCmd.Flags().BoolVar(&updateForce, "force", false, "With --libexec, reinstall a tool that is up to date")
	updateCmd.Flags().BoolVar(&updateLibexec, "libexec", false, "Install or update the toolchain, not the caches")
}

// libexecHostError refuses --libexec inside a container.
func libexecHostError(insideContainer bool) error {
	if insideContainer {
		return errLibexecInContainer
	}
	return nil
}

func runUpdate(cmd *cobra.Command, args []string) error {
	if updateLibexec {
		return updateToolchain(cmd.Context(), args)
	}
	return refreshSources(cmd.Context())
}

// refreshSources fetches the recipes and helpers of every source again. It is an error when none could be.
func refreshSources(ctx context.Context) error {
	if err := config.RefreshCatalogCache(); err != nil {
		return fmt.Errorf("cannot clear the recipe cache: %w", err)
	}
	cat, err := config.OpenCatalog(ctx)
	if err != nil {
		return err
	}
	for _, src := range cat {
		utils.PrintMessage("Reading recipes and helpers from %s (%s)", src.Name, src.Base)
	}
	recipes := cat.Entries(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	config.WarnUnreachableSources(ctx, cat)
	if !slices.ContainsFunc(cat, func(s *catalog.Source) bool { return s.Err == nil && !s.Stale }) {
		return errNoSourceRefreshed
	}
	offers, err := helper.ReadOffers(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	found := utils.Count(len(recipes), "recipe")
	if err == nil {
		found += " and " + utils.Count(len(offers), "helper")
	}
	utils.PrintSuccess("%s available", found)
	return nil
}

// updateToolchain installs or updates the named tools, or all of them with no names.
func updateToolchain(ctx context.Context, tools []string) error {
	if err := libexecHostError(config.IsInsideContainer()); err != nil {
		return err
	}
	if err := libexec.Update(ctx, updateForce, tools...); err != nil {
		return err
	}
	versions, err := libexec.Versions(ctx)
	if err != nil {
		return err
	}
	utils.PrintSuccess("The toolchain is ready:")
	for _, v := range versions {
		utils.PrintMessage("  %-10s %s", v.Name, v.Version)
	}
	return nil
}
