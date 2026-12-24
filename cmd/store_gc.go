package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
	"github.com/spf13/cobra"
)

func newStoreRemoveCmd() *cobra.Command {
	var identity string
	var dryRun, asJSON bool
	cmd := &cobra.Command{
		Use:     "remove [flags] <name>@<identity>",
		Aliases: []string{"rm"},
		Short:   "Remove one store entry",
		Long: `Delete one build from the store, chosen by name and identity.

- Only store entries. Use ` + "`condatainer remove`" + ` for a plain-name overlay.
- It fails while a container is using the entry.
- A write-protected overlay is never removed.
- It asks before removing an entry that cannot be verified. -y answers yes.`,
		Example: `  condatainer store remove star/2.7.11b@9f2c1ab
  condatainer store remove star/2.7.11b --identity 9f2c1ab`,
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			name, query, err := splitStoreAddress(args[0], identity)
			if err != nil {
				return err
			}
			return runStoreRemove(cmd, name, query, dryRun, asJSON)
		},
	}
	cmd.Flags().StringVar(&identity, "identity", "", "Complete identity or unambiguous digest prefix")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show which entry would be removed, without removing")
	jsonFlag(cmd.Flags(), &asJSON)
	return cmd
}

// runStoreRemove removes the entry an address names, or with dryRun only checks
// that it could be: its lock is free and it is not write-protected.
//   - An entry that cannot be verified is removed only after a yes. With asJSON and no -y it is only reported.
//   - An entry that is found and cannot be removed is kept, with the reason, and ends the command with its error after the document is printed.
func runStoreRemove(cmd *cobra.Command, name string, query store.IdentityQuery, dryRun, asJSON bool) error {
	entry, err := store.FindEntry(name, query, nil)
	if err != nil {
		return err
	}
	if entry.Invalid != "" {
		dryRun = dryRun || previewOnly(asJSON)
		if !asJSON {
			utils.PrintWarning("%s cannot be verified: %s", entry.Path, entry.Invalid)
		}
	}
	err = entry.CheckRemovable()
	if err == nil && !dryRun {
		if entry.Invalid != "" && !utils.ShouldAnswerYes() &&
			!utils.Confirm(cmd.Context(), os.Stderr, "Remove it? Cannot be undone. [y/N]: ") {
			return nil
		}
		err = entry.Remove()
	}
	rec := storedRecord(entry.Candidate)
	var removed []report.Removed
	var kept []report.Kept
	if err != nil {
		reason := report.KeptFailed
		switch {
		case errors.Is(err, image.ErrInUse):
			reason = report.KeptInUse
		case errors.Is(err, image.ErrProtected):
			reason = report.KeptProtected
		}
		kept = append(kept, report.Kept{Overlay: rec.Overlay, Location: rec.Location, Reason: reason, Error: err.Error()})
	} else {
		removed = append(removed, report.Removed{Overlay: rec.Overlay, Location: rec.Location})
	}

	switch {
	case asJSON:
		if werr := writeRemovalDoc(cmd.OutOrStdout(), dryRun, removed, kept); werr != nil {
			return werr
		}
	case err != nil:
	case dryRun:
		utils.PrintMessage("Would remove %s%s", entryLabel(entry), config.LayerNote(entry.Path))
		utils.PrintMessage("Dry run: nothing was removed.")
	default:
		utils.PrintSuccess("Removed %s%s", entryLabel(entry), config.LayerNote(entry.Path))
	}
	return err
}

// entryLabel is an entry's path, with its identity when it was verified.
func entryLabel(entry store.Entry) string {
	if entry.Invalid != "" {
		return entry.Path
	}
	return fmt.Sprintf("%s (%s)", entry.Path, store.FormatKeyRef(entry.Identity))
}

func newStoreGCCmd() *cobra.Command {
	var (
		graceDay int
		layer    string
		jsonOut  bool
	)
	cmd := &cobra.Command{
		Use:   "gc",
		Short: "Report reclaimable store entries, or delete them",
		Long: `Report which store entries can be deleted and how much space that frees.

- It lists what can be deleted, then asks before deleting. -y answers yes.
- A deletable entry is past the grace period, unused, and matches its identity.
- One that cannot be verified is kept. Delete it with ` + "`store remove`" + `.
- Age is the newest of the access, modification and change times.
- Each row names the deciding time. All "ctime" means no access times are kept.
- Deleting requires -l.`,
		Example: `  condatainer store gc
  condatainer store gc --layer user --grace 60
  condatainer store gc --layer user -y`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dirs, err := storeGCDirs(layer)
			if err != nil {
				return err
			}
			opts := store.GCOptions{Dirs: dirs, Grace: time.Duration(graceDay) * 24 * time.Hour}
			if jsonOut {
				// An unanswered question is a no: without -y it only reports.
				opts.Apply = !previewOnly(true)
				collected, err := store.GC(opts)
				if err != nil {
					return err
				}
				return writeCollection(cmd.OutOrStdout(), collected)
			}
			found, err := store.GC(opts)
			if err != nil {
				return err
			}
			printGCReport(found)
			if len(found.Collectable) == 0 {
				return nil
			}
			if layer == "" {
				utils.PrintHint("add --layer to choose where to delete from")
				return nil
			}
			if !utils.ShouldAnswerYes() && !utils.Confirm(cmd.Context(), os.Stderr,
				fmt.Sprintf("Remove %s? Cannot be undone. [y/N]: ", entryCount(len(found.Collectable)))) {
				return nil
			}
			opts.Apply = true
			removed, err := store.GC(opts)
			if err != nil {
				return err
			}
			utils.PrintSuccess("Removed %s, %s freed%s.",
				entryCount(len(removed.Collectable)), units.FormatSize(removed.Reclaimable), config.LayerNote(collectablePaths(removed)...))
			return nil
		},
	}
	cmd.Flags().IntVar(&graceDay, "grace", 0, "Never collect an entry younger than this many days (0 uses store_gc_grace)")
	cmd.Flags().StringVarP(&layer, "layer", "l", "", "Limit to a layer: "+layerChoices)
	jsonFlag(cmd.Flags(), &jsonOut)
	cmd.RegisterFlagCompletionFunc("layer", //nolint:errcheck
		func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
			return []string{"user", "cnt-root", "extra-root"}, cobra.ShellCompDirectiveNoFileComp
		})
	return cmd
}

// storeGCDirs narrows the writable image roots to the layer --layer names.
//   - Empty means every writable root, which only a report may have: store.GC refuses an applied run with no scope.
//   - A layer that is not configured is an error rather than an empty report, since "nothing to collect" and "you named a layer that has no root" are answers someone would act on differently.
func storeGCDirs(layer string) ([]string, error) {
	if layer == "" {
		return nil, nil
	}
	return imageDirsOfLayer(layer)
}

// printGCReport shows what was found, largest first. An entry that cannot be
// verified is a warning, since no later run frees it. The other kept entries are
// a count, with their reasons at debug level.
func printGCReport(found *store.GCReport) {
	for _, entry := range found.Collectable {
		label := entry.Name
		if entry.Staging {
			label = "abandoned staging file"
		}
		fmt.Fprintf(os.Stdout, "  %-10s %-28s %8s  %s (%s)\n", "collectable", label,
			units.FormatSize(entry.Size), entry.Path,
			fmt.Sprintf("%s %s", entry.Basis, units.FormatDuration(entry.Age)))
	}
	for _, entry := range found.Retained {
		if entry.Invalid {
			utils.PrintWarning("Kept %s: cannot be verified: %s", entry.Path, entry.Reason)
			continue
		}
		utils.PrintDebug("kept %s: %s", entry.Path, entry.Reason)
	}
	if len(found.Collectable) == 0 {
		utils.PrintSuccess("Nothing to collect (%s kept, grace %s).",
			entryCount(len(found.Retained)), units.FormatDuration(found.Grace))
		return
	}
	utils.PrintSuccess("%s collectable, %s reclaimable%s.",
		entryCount(len(found.Collectable)), units.FormatSize(found.Reclaimable), config.LayerNote(collectablePaths(found)...))
}

// entryCount words a number of store entries, such as "1 entry" or "3 entries".
func entryCount(n int) string {
	if n == 1 {
		return "1 entry"
	}
	return fmt.Sprintf("%d entries", n)
}

// collectablePaths lists the paths of the entries a gc run found.
func collectablePaths(found *store.GCReport) []string {
	paths := make([]string, len(found.Collectable))
	for i, entry := range found.Collectable {
		paths[i] = entry.Path
	}
	return paths
}

// writeCollection prints the document of a store collection: the entries it
// took, or in a report would take, and the ones it left with the reason.
func writeCollection(w io.Writer, collected *store.GCReport) error {
	entries := report.List[report.Collected]{}
	for _, entry := range collected.Collectable {
		loc := plannedLocation(entry.Path, false)
		loc.Layout, loc.Size = store.LayoutStored, entry.Size
		entries = append(entries, report.Collected{
			Overlay: report.Overlay{Name: entry.Name}, Location: loc, Identity: entry.Identity,
			Age: int64(entry.Age.Seconds()), Basis: string(entry.Basis), Staging: entry.Staging,
		})
	}
	kept := report.List[report.CollectKept]{}
	for _, entry := range collected.Retained {
		kept = append(kept, report.CollectKept{Path: entry.Path, Reason: entry.Reason})
	}
	grace := int64(collected.Grace.Seconds())
	if collected.Applied {
		return report.Write(w, &report.Collection{Grace: grace, Reclaimed: collected.Reclaimable, Removed: entries, Kept: kept})
	}
	return report.Write(w, &report.CollectionPlan{Grace: grace, Reclaimable: collected.Reclaimable, WouldRemove: entries, Kept: kept})
}
