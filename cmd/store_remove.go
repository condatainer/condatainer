package cmd

import (
	"errors"
	"fmt"
	"os"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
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
	cmd.Flags().StringVar(&identity, "identity", "", "Identity of the build, or its first characters")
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
		case errors.Is(err, store.ErrFolderReadOnly):
			reason = report.KeptProtected
			err = fmt.Errorf("%s cannot be removed: %w", entryLabel(entry), err)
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
