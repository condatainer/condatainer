package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
	"github.com/spf13/cobra"
)

func newStoreRemoveCmd() *cobra.Command {
	var identity, layer string
	var dryRun, asJSON bool
	cmd := &cobra.Command{
		Use:     "remove [flags] -l <layer> <name>@<identity>",
		Aliases: []string{"rm"},
		Short:   "Remove one store entry from a layer",
		Long: `Delete one build from a layer's store, chosen by name and identity.

- Only store entries. Use ` + "`condatainer remove`" + ` for a plain-name overlay.
- It fails while a container is using the entry.
- A write-protected overlay is never removed.
- It asks before removing an entry that cannot be verified. -y answers yes.`,
		Example: `  condatainer store remove star/2.7.11b@9f2c1ab -l user
  condatainer store remove star/2.7.11b --identity 9f2c1ab -l cnt-root`,
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			name, query, err := splitStoreAddress(args[0], identity)
			if err != nil {
				return err
			}
			dirs, err := requiredLayerDirs(layer)
			if err != nil {
				return err
			}
			return runStoreRemove(cmd, name, query, dirs, dryRun, asJSON)
		},
	}
	cmd.Flags().StringVar(&identity, "identity", "", "Complete identity or unambiguous digest prefix")
	storeLayerFlag(cmd, &layer, "Required layer")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show which entry would be removed, without removing")
	jsonFlag(cmd.Flags(), &asJSON)
	return cmd
}

// runStoreRemove removes the entry an address names in the directories of a layer, or with dryRun only checks
// that it could be: its lock is free and it is not write-protected.
//   - An entry that cannot be verified is removed only after a yes. With asJSON and no -y it is only reported.
//   - An entry that is found and cannot be removed is kept, with the reason, and ends the command with its error after the document is printed.
func runStoreRemove(cmd *cobra.Command, name string, query store.IdentityQuery, dirs []string, dryRun, asJSON bool) error {
	entry, err := store.FindEntry(name, query, dirs)
	if err != nil {
		return inLayer(dirs, err)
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
		utils.PrintMessage("Would remove %s from the store%s.", entryLabel(entry), config.LayerNote(entry.Path))
		utils.PrintMessage("Dry run: nothing was removed.")
	default:
		utils.PrintSuccess("Removed %s from the store%s.", entryLabel(entry), config.LayerNote(entry.Path))
	}
	return err
}

// entryLabel is an entry's address, or its path when it could not be verified and has none.
func entryLabel(entry store.Entry) string {
	if entry.Invalid != "" {
		return entry.Path
	}
	return utils.StyleName(storeAddress(entry.Candidate))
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
		Long: `List the store entries, and say which can be deleted or why one is kept.

- An entry can be deleted once it was not read or changed for the grace period.
- One in use, write-protected or that cannot be verified is always kept.
- To delete one that cannot be verified, use ` + "`store remove`" + `.
- If every row says "last changed", the file system keeps no access times.
- Deleting requires -l. It asks first, and -y answers yes.`,
		Example: `  condatainer store gc
  condatainer store gc -l user --grace 60
  condatainer store gc -l user -y`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dirs, err := storeLayerDirs(layer)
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
	cmd.Flags().IntVar(&graceDay, "grace", 0, "Keep entries younger than N days (0: store_gc_grace)")
	storeLayerFlag(cmd, &layer, "Limit to a layer")
	jsonFlag(cmd.Flags(), &jsonOut)
	return cmd
}

// printGCReport lists the entries by images directory, each with what happens to
// it: the ones that can be deleted first, largest first, then the kept ones.
//   - An entry that cannot be verified is a warning, since no later run frees it.
func printGCReport(found *store.GCReport) {
	rows := gcRows(found)
	labelWidth, sizeWidth := 0, 0
	for _, row := range rows {
		labelWidth, sizeWidth = max(labelWidth, len(row.label)), max(sizeWidth, len(row.size))
	}
	root := ""
	for _, row := range rows {
		if row.root != root {
			if root != "" {
				fmt.Println()
			}
			root = row.root
			fmt.Println(dirHeader(root))
		}
		fmt.Printf("%-*s  %*s  %s\n", labelWidth, row.label, sizeWidth, row.size, row.status)
	}
	for _, entry := range found.Retained {
		if entry.Root == "" {
			utils.PrintWarning("Kept %s: %s", entry.Path, keptCause(entry))
		}
	}
	if len(found.Collectable) == 0 {
		utils.PrintSuccess("Nothing to delete (%s kept, grace %s).",
			entryCount(len(found.Retained)), units.FormatDuration(found.Grace))
		return
	}
	utils.PrintSuccess("%s can be deleted, %s in total%s.",
		entryCount(len(found.Collectable)), units.FormatSize(found.Reclaimable), config.LayerNote(collectablePaths(found)...))
}

// gcRow is one line of the report of store gc.
type gcRow struct{ root, label, size, status string }

// gcRows words the entries of a report, directory by directory in scan order.
func gcRows(found *store.GCReport) []gcRow {
	var rows []gcRow
	for _, root := range found.Dirs {
		for _, entry := range found.Collectable {
			if entry.Root == root {
				rows = append(rows, gcRow{root, gcLabel(entry.Name, entry.Identity, entry.Path), units.FormatSize(entry.Size),
					"can be deleted, " + lastTouched(entry.Basis, entry.Age)})
			}
		}
		for _, entry := range found.Retained {
			if entry.Root == root {
				rows = append(rows, gcRow{root, gcLabel(entry.Name, entry.Identity, entry.Path), units.FormatSize(entry.Size),
					"kept, " + keptCause(entry)})
			}
		}
	}
	return rows
}

// gcLabel is an entry's address, or the filename of a partial file, which has none.
func gcLabel(name string, identity meta.KeyRef, path string) string {
	if name == "" {
		return filepath.Base(path)
	}
	return storeAddress(store.Candidate{Name: name, Identity: identity})
}

// keptCause says why an entry is kept, without the path its reason may start with
// or the advice that may follow it.
func keptCause(entry store.Retained) string {
	switch {
	case entry.Basis != "":
		return lastTouched(entry.Basis, entry.Age)
	case entry.Invalid:
		return "cannot be verified: " + entry.Reason
	}
	cause, _, _ := strings.Cut(strings.TrimPrefix(entry.Reason, entry.Path+" "), "; ")
	return strings.TrimPrefix(cause, "is ")
}

// lastTouched words an entry's age in its largest unit. Only an access time says that it was read.
func lastTouched(basis store.Basis, age time.Duration) string {
	verb := "changed"
	if basis == store.BasisAtime {
		verb = "read"
	}
	unit := time.Minute
	switch {
	case age >= 24*time.Hour:
		unit = 24 * time.Hour
	case age >= time.Hour:
		unit = time.Hour
	case age < time.Minute:
		return "last " + verb + " just now"
	}
	return fmt.Sprintf("last %s %s ago", verb, units.FormatDuration(age.Truncate(unit)))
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
