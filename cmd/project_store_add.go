package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact/compare"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/project/restore"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
	"github.com/spf13/cobra"
)

func newProjectStoreAddCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "add [pins...]",
		Short: "Copy resolved overlays into the project store",
		Long: `Copy the project's resolved overlays into the project store.

- ` + "`project restore -l project`" + ` gets the ones that are not installed.
- It lists what it copies and asks first. -y answers yes.`,
		Example: `  condatainer project store add                # Every pin
  condatainer project store add samtools/1.22  # One pin`,
		Args:         cobra.ArbitraryArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := projectRoot(true)
			if err != nil {
				return err
			}
			found, err := buildsToAdd(cmd.Context(), root, args)
			if err != nil {
				return err
			}
			writeAdditions(cmd.OutOrStdout(), found.add)
			var missing error
			if len(found.missing) > 0 {
				utils.PrintWarning("Not installed here: %s", strings.Join(found.missing, ", "))
				utils.PrintHint("`condatainer project restore -l project` gets them.")
				missing = fmt.Errorf("%s not installed", utils.Count(len(found.missing), "overlay"))
			}
			if len(found.add) == 0 {
				if missing == nil {
					utils.PrintSuccess("Nothing to add.")
				}
				return missing
			}
			var size int64
			for _, one := range found.add {
				size += one.size
			}
			if !utils.ShouldAnswerYes() && !utils.Confirm(cmd.Context(), os.Stderr, fmt.Sprintf(
				"Copy %s (%s) into the project? [y/N]: ", utils.Count(len(found.add), "overlay"), units.FormatSize(size))) {
				return missing
			}
			if err := addBuilds(root, found.add); err != nil {
				return err
			}
			return missing
		},
	}
}

// addition is one installed build to copy into the project.
type addition struct {
	name, path string
	// standsFor is the pinned identity this build is an equivalent of, "" when it is the pinned one.
	standsFor string
	size      int64
	artifact  compare.Artifact
}

// address names the build as the listing and the store commands do.
func (a addition) address() string { return a.name + "@" + shortDigest(a.artifact.IdentityRef()) }

// additions is what a project could take in from this machine.
type additions struct {
	add []addition
	// missing are the pinned overlays that are not installed.
	missing []string
}

// buildsToAdd finds the builds the named pins of the project at root use that are installed outside it. No args means every pin.
//   - A path pin is left out: its file is in the project already.
//   - A build dependency no pin names is left out too: a run does not need it.
func buildsToAdd(ctx context.Context, root string, args []string) (additions, error) {
	var found additions
	l, err := lock.Load(root)
	if err != nil {
		return found, err
	}
	pins, err := typedPins(root, l, args)
	if err != nil {
		return found, err
	}
	plan := restore.Compute(root, l, restore.Options{Pins: pins})
	if !plan.Runnable() {
		return found, errors.New(strings.Join(plan.Problems, "\n  "))
	}
	inProject := lock.ImagesPath(root) + string(os.PathSeparator)
	for _, step := range plan.Steps {
		asked := len(pins) == 0 || slices.ContainsFunc(step.Requests, func(request string) bool { return slices.Contains(pins, request) })
		switch {
		case !step.Direct || step.Destination != "" || !asked:
		case step.Action != restore.ActionAdopt:
			found.missing = append(found.missing, step.Name)
		case !strings.HasPrefix(step.Path, inProject):
			one, err := additionAt(step.Path)
			if err != nil {
				return found, fmt.Errorf("cannot read %s: %w", step.Path, err)
			}
			if !step.Found.Empty() {
				one.standsFor = shortDigest(step.Identity)
			}
			found.add = append(found.add, one)
		}
	}
	return found, ctx.Err()
}

// additionAt reads the build in the file at path.
func additionAt(path string) (addition, error) {
	artifact, err := compare.Read(path)
	if err != nil {
		return addition{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return addition{}, err
	}
	return addition{name: artifact.Name, path: path, size: info.Size(), artifact: artifact}, nil
}

// writeAdditions lists what is copied, with its size and the layer it comes from.
func writeAdditions(w io.Writer, adds []addition) {
	for _, one := range adds {
		note := ""
		if one.standsFor != "" {
			note = "  " + utils.StyleWarning(fmt.Sprintf("(equivalent, not %s)", one.standsFor))
		}
		fmt.Fprintf(w, "add  %s  %s%s%s\n", one.address(), units.FormatSize(one.size), config.LayerNote(one.path), note)
	}
}

// addBuilds copies each build into the store of the project at root.
func addBuilds(root string, adds []addition) error {
	dir := lock.ImagesPath(root)
	for _, one := range adds {
		// Locked while it is read, so a collection cannot remove it.
		reading, err := image.AcquireLock(one.path, false)
		if err != nil {
			return err
		}
		_, err = store.InstallFile(one.name, one.artifact.IdentityRef(), one.path, store.BeginOptions{
			ImagesDir: dir, SearchDirs: []string{dir}, Equiv: one.artifact.EquivRef(), StoreOnly: true, ProjectDir: dir})
		reading.Close() //nolint:errcheck
		if err != nil {
			return fmt.Errorf("cannot copy %s: %w", one.name, err)
		}
		utils.PrintSuccess("Copied %s into the project.", utils.StyleName(one.address()))
	}
	return nil
}
