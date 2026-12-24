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
		Example: `  condatainer store add ./star-2.7.11b.sqf
  condatainer store add /scratch/builds/star.sqf --layer user`,
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			source := args[0]
			if !utils.IsSqf(source) {
				return fmt.Errorf("%s is not a .sqf: only a read-only overlay has an identity to file it under", source)
			}
			if err := utils.CheckFile(source); err != nil {
				return fmt.Errorf("%s %w", source, err)
			}
			dir, err := storeAddDir(layer)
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

			// A named layer scopes the search for an existing copy to that layer.
			// Left to search every root, an identity installed anywhere would be
			// adopted and nothing written — which is right when no destination was
			// asked for, and wrong when one was: copying a build into the directory
			// that owns a name is exactly how `store use` says to lift a shadow.
			opts := store.BeginOptions{ImagesDir: dir, Equiv: artifact.EquivRef(), StoreOnly: true}
			if cmd.Flags().Changed("layer") {
				opts.SearchDirs = []string{dir}
			}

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
				utils.PrintSuccess("Added %s%s", candidate.Path, config.LayerNote(candidate.Path))
			} else {
				// Begin adopted a copy that was already installed, which may be in
				// another directory entirely. Say where, so "nothing was written"
				// is never read as "installed here".
				utils.PrintSuccess("Already installed at %s%s", candidate.Path, config.LayerNote(candidate.Path))
			}
			utils.PrintMessage("  %s  %s", utils.StyleName(candidate.Name), store.FormatKeyRef(candidate.Identity))
			return nil
		},
	}
	cmd.Flags().StringVarP(&layer, "layer", "l", "", "Add to this layer: "+layerChoices)
	jsonFlag(cmd.Flags(), &asJSON)
	cmd.RegisterFlagCompletionFunc("layer", //nolint:errcheck
		func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
			return []string{"user", "cnt-root", "extra-root"}, cobra.ShellCompDirectiveNoFileComp
		})
	return cmd
}

// storeAddDir resolves which images directory receives the artifact.
func storeAddDir(layer string) (string, error) {
	if layer == "" {
		dir, err := config.GetWritableImagesDir()
		if err != nil {
			return "", fmt.Errorf("no writable images directory found: %w", err)
		}
		return dir, nil
	}
	selected, err := config.ParseDataLayer(layer)
	if err != nil {
		return "", err
	}
	return config.GetWritableImagesDirIn(selected)
}
