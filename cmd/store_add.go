package cmd

import (
	"fmt"

	"github.com/condatainer/condatainer/internal/artifact/compare"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

func newStoreAddCmd() *cobra.Command {
	var layer string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "add [flags] <file.sqf>",
		Short: "Install an existing overlay file into the store",
		Long: `Copy one .sqf into the store.

- It is filed under the name and identity inside the file, not its filename.
- The source file is copied, never moved.
- To choose the path, use ` + "`create -p`" + ` or ` + "`registry pull -p`" + `.`,
		Example: `  condatainer store add ./star-2.7.11b.sqf -l user
  condatainer store add /scratch/builds/star.sqf -l cnt-root`,
		Args:              cobra.ExactArgs(1),
		SilenceUsage:      true,
		ValidArgsFunction: completeFileArgs(sqfExts),
		RunE: func(cmd *cobra.Command, args []string) error {
			dirs, err := requiredLayerDirs(layer)
			if err != nil {
				return err
			}
			source := args[0]
			if !utils.IsSqf(source) {
				return fmt.Errorf("%s is not a .sqf: only a read-only overlay has an identity to file it under", source)
			}
			if err := utils.CheckFile(source); err != nil {
				return fmt.Errorf("%s %w", source, err)
			}
			if err := requireFormat(source); err != nil {
				return err
			}
			dir, err := config.GetWritableImagesDirIn(config.ClassifyDataDir(dirs[0]))
			if err != nil {
				return err
			}
			artifact, err := compare.Read(source)
			if err != nil {
				return fmt.Errorf("cannot read the identity of %s: %s", source, compare.Reason(err))
			}
			// The store files an artifact under its keys, and a frozen environment
			// has none — it is a project's own environment, addressed by path.
			// Filed here it would land under an empty identity, and every project's
			// would land under the same name.
			if artifact.Format == meta.BuildTypeSnapshot {
				return fmt.Errorf("%s is a snapshot: it belongs to its project and is addressed by path, so it is never filed in the store", source)
			}

			if reason := artifact.Unusable(); reason != "" {
				return fmt.Errorf("cannot read the identity of %s:\n%s", source, reason)
			}

			// Only this layer is searched for an existing copy, so a build another
			// layer has is still added here.
			opts := store.BeginOptions{ImagesDir: dir, SearchDirs: dirs, Equiv: artifact.EquivRef(), StoreOnly: true}

			// Whether the build is already installed is read before the install,
			// which adopts an existing copy without saying so.
			identity := artifact.IdentityRef()
			_, _, notInstalled := store.ResolveIdentity(artifact.Name, store.IdentityQuery{Scheme: identity.Scheme, SHA256: identity.SHA256}, opts.SearchDirs)

			candidate, err := store.InstallFile(artifact.Name, identity, source, opts)
			if err != nil {
				return err
			}
			added := notInstalled != nil
			if asJSON {
				return report.Write(cmd.OutOrStdout(), &report.Added{Overlay: storedRecord(candidate), Added: added})
			}
			if added {
				utils.PrintSuccess("Added %s to the store%s.", utils.StyleName(storeAddress(candidate)), config.LayerNote(candidate.Path))
			} else {
				utils.PrintSuccess("Already installed: %s%s.", utils.StyleName(storeAddress(candidate)), config.LayerNote(candidate.Path))
			}
			builds := store.Scan(store.ScanOptions{Name: candidate.Name}).Candidates
			if note := nameNote(candidate, resolvedNames()[candidate.Name], builds); note != "" {
				utils.PrintMessage("  %s", note)
			}
			return nil
		},
	}
	storeLayerFlag(cmd, &layer, "Required layer")
	jsonFlag(cmd.Flags(), &asJSON)
	return cmd
}

// nameNote says what a build's plain name resolves to when that is not the build, and is empty when it is.
//   - resolved is the path the name resolves to, empty for none. builds are the verified builds of the name.
func nameNote(candidate store.Candidate, resolved string, builds []store.Candidate) string {
	if resolved == "" {
		return candidate.Name + " resolves to no build."
	}
	for _, build := range builds {
		if build.Path != resolved {
			continue
		}
		if build.Identity == candidate.Identity {
			return ""
		}
		return fmt.Sprintf("%s still resolves to %s%s.", candidate.Name, storeAddress(build), config.LayerNote(resolved))
	}
	return candidate.Name + " does not resolve to it."
}
