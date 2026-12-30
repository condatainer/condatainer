package cmd

import (
	"errors"
	"fmt"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

func newProjectStoreShareCmd() *cobra.Command {
	var layer string
	cmd := &cobra.Command{
		Use:   "share -l <layer> <name>@<identity>",
		Short: "Share an overlay in the project through a layer",
		Long: `Share one overlay installed inside the project, as a copy in a layer's store.

- Give it as ` + "`project store list`" + ` shows it.
- The project keeps its own copy.
- It is skipped when the layer already has the build.`,
		Example:      `  condatainer project store share star/2.7.11b@9f2c1ab -l user`,
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(_ *cobra.Command, args []string) error {
			root, err := projectRoot(true)
			if err != nil {
				return err
			}
			dirs, err := requiredLayerDirs(layer)
			if err != nil {
				return err
			}
			dir, err := config.GetWritableImagesDirIn(config.ClassifyDataDir(dirs[0]))
			if err != nil {
				return err
			}
			candidate, added, err := shareKeptBuild(root, args[0], dir, dirs)
			if err != nil {
				return err
			}
			address := utils.StyleName(storeAddress(candidate))
			if added {
				utils.PrintSuccess("Copied %s to the store%s.", address, config.LayerNote(candidate.Path))
			} else {
				utils.PrintSuccess("Already installed: %s%s.", address, config.LayerNote(candidate.Path))
			}
			builds := store.Scan(store.ScanOptions{Name: candidate.Name}).Candidates
			if note := nameNote(candidate, resolvedNames()[candidate.Name], builds); note != "" {
				utils.PrintMessage("  %s", note)
			}
			return nil
		},
	}
	storeLayerFlag(cmd, &layer, "Required layer")
	return cmd
}

// shareKeptBuild copies the build address names from the store of the project at root into the store of dir.
//   - dirs are the images directories of the layer of dir. A build one of them has is returned, and added is false.
func shareKeptBuild(root, address, dir string, dirs []string) (candidate store.Candidate, added bool, err error) {
	name, query, err := splitStoreAddress(address, "")
	if err != nil {
		return candidate, false, err
	}
	kept := store.Scan(store.ScanOptions{Dirs: []string{lock.ImagesPath(root)}, Name: name, Stored: true})
	source, err := store.ResolveIdentityIn(name, query, kept)
	if errors.Is(err, store.ErrNotFound) {
		return candidate, false, fmt.Errorf("the project has no overlay %s; see `condatainer project store list`", address)
	}
	if err != nil {
		return candidate, false, err
	}
	// Locked while it is read, so a collection cannot remove it.
	reading, err := image.AcquireLock(source.Path, false)
	if err != nil {
		return candidate, false, err
	}
	defer reading.Close() //nolint:errcheck

	identity := store.IdentityQuery{Scheme: source.Identity.Scheme, SHA256: source.Identity.SHA256}
	_, _, missing := store.ResolveIdentity(source.Name, identity, dirs)
	candidate, err = store.InstallFile(source.Name, source.Identity, source.Path,
		store.BeginOptions{ImagesDir: dir, SearchDirs: dirs, Equiv: source.Equiv, StoreOnly: true})
	return candidate, missing != nil, err
}
