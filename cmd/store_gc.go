package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
	"github.com/spf13/cobra"
)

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

- Without -l it covers every layer you can write to, and deletes nothing.
- With -l it asks before it deletes. -y answers yes.`,
		Example: `  condatainer store gc
  condatainer store gc -l user --grace 60
  condatainer store gc -l user -y`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("grace") && graceDay < 1 {
				return fmt.Errorf("--grace %d: must be at least 1", graceDay)
			}
			dirs, err := storeLayerDirs(layer)
			if err != nil {
				return err
			}
			opts := store.GCOptions{Dirs: dirs, Grace: time.Duration(graceDay) * 24 * time.Hour}
			if jsonOut {
				// An unanswered question is a no: without -y it only reports.
				opts.Apply = !previewOnly(true)
				if opts.Apply {
					if _, err := requiredLayerDirs(layer); err != nil {
						return err
					}
				}
				collected, err := store.GC(opts)
				if err != nil {
					return err
				}
				if err := writeCollection(cmd.OutOrStdout(), collected); err != nil {
					return err
				}
				return notDeleted(collected)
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
				utils.PrintHint("--layer is required to delete: %s", config.LayerChoices)
				return nil
			}
			if !utils.ShouldAnswerYes() && !utils.Confirm(cmd.Context(), os.Stderr,
				fmt.Sprintf("Remove %s? Cannot be undone. [y/N]: ", utils.Count(len(found.Collectable), "entry"))) {
				return nil
			}
			opts.Apply, opts.After = true, found
			removed, err := store.GC(opts)
			if err != nil {
				return err
			}
			for _, entry := range removed.Retained {
				if entry.Failed {
					utils.PrintWarning("Kept %s: %s", gcLabel(entry.Name, entry.Identity, entry.Path), keptCause(entry))
				}
			}
			if len(removed.Collectable) > 0 {
				utils.PrintSuccess("Removed %s, %s freed%s.",
					utils.Count(len(removed.Collectable), "entry"), units.FormatSize(removed.Reclaimable), config.LayerNote(collectablePaths(removed)...))
			}
			return notDeleted(removed)
		},
	}
	cmd.Flags().IntVar(&graceDay, "grace", 0, "Days an unused entry is kept (default: store_gc_grace)")
	storeLayerFlag(cmd, &layer, "Limit to a layer")
	jsonFlag(cmd.Flags(), &jsonOut)
	return cmd
}

// notDeleted is the error of a deletion that left entries it was to take, or nil.
func notDeleted(collected *store.GCReport) error {
	failed := 0
	for _, entry := range collected.Retained {
		if entry.Failed {
			failed++
		}
	}
	if failed == 0 {
		return nil
	}
	return fmt.Errorf("%d of %s not deleted", failed, utils.Count(failed+len(collected.Collectable), "entry"))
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
			utils.Count(len(found.Retained), "entry"), units.FormatDuration(found.Grace))
		return
	}
	utils.PrintSuccess("%s can be deleted, %s in total%s.",
		utils.Count(len(found.Collectable), "entry"), units.FormatSize(found.Reclaimable), config.LayerNote(collectablePaths(found)...))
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
