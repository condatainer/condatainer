package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/project/publish"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
	"github.com/spf13/cobra"
)

func newProjectStoreGCCmd() *cobra.Command {
	var gitHistory bool
	cmd := &cobra.Command{
		Use:   "gc",
		Short: "Remove overlays in the project that nothing pins",
		Long: `Remove the overlays kept in the project that the lock does not pin.

- One a pin uses in place of its own build is kept.
- One in use or write-protected is kept.
- One with no registry recorded may be impossible to get back.
- It lists what it removes and asks first. -y answers yes.`,
		Example: `  condatainer project store gc
  condatainer project store gc --git-history`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			root, err := projectRoot(true)
			if err != nil {
				return err
			}
			unused, err := unusedBuilds(cmd.Context(), root, gitHistory)
			if err != nil {
				return err
			}
			writeUnusedBuilds(cmd.OutOrStdout(), unused)
			if len(unused.remove) == 0 {
				utils.PrintSuccess("Nothing to remove.")
				return nil
			}
			if !utils.ShouldAnswerYes() && !utils.Confirm(cmd.Context(), os.Stderr,
				fmt.Sprintf("Remove %s? Cannot be undone. [y/N]: ", utils.Count(len(unused.remove), "overlay"))) {
				return nil
			}
			return removeBuilds(unused.remove)
		},
	}
	cmd.Flags().BoolVar(&gitHistory, "git-history", false, "Also keep what earlier commits on this branch pin (needs a full clone)")
	return cmd
}

// unused is what a collection of the project's builds found.
type unused struct {
	remove []project.KeptBuild
	// held are the builds nothing uses that cannot be removed, and why.
	held   []project.KeptBuild
	causes []error
}

// unusedBuilds finds the builds of the project at root that the lock does not use, and with gitHistory no earlier lock pins.
//   - A lock that does not verify, or pins nothing, is refused: it would name no build to keep.
func unusedBuilds(ctx context.Context, root string, gitHistory bool) (unused, error) {
	var found unused
	l, err := lock.Load(root)
	if err != nil {
		return found, err
	}
	verified, problems := lock.Verify(root, l)
	if problems = lock.WithoutGaps(problems); len(problems) > 0 {
		messages := make([]string, len(problems))
		for i, problem := range problems {
			messages[i] = problem.String()
		}
		return found, fmt.Errorf("the lock is not valid, so nothing was removed:\n  %s", strings.Join(messages, "\n  "))
	}
	if len(l.Pins) == 0 {
		return found, errors.New("the project pins nothing, so nothing was removed")
	}
	var older map[string]bool
	if gitHistory {
		older = map[string]bool{}
		if err := publish.EachHistoricLock(ctx, root, func(earlier *lock.Lock) { project.PinNames(earlier, older) }); err != nil {
			return found, err
		}
	}
	builds, issues := project.KeptBuilds(root, l, verified, older)
	for _, issue := range issues {
		utils.PrintWarning("Kept %s, which cannot be verified: %s", issue.Path, issue.Error)
	}
	for _, build := range builds {
		if build.Use != project.UseNone {
			continue
		}
		if err := (store.Entry{Candidate: build.Candidate}).CheckRemovable(); err != nil {
			found.held, found.causes = append(found.held, build), append(found.causes, err)
			continue
		}
		found.remove = append(found.remove, build)
	}
	return found, nil
}

// writeUnusedBuilds lists what a collection removes and what it cannot.
func writeUnusedBuilds(w io.Writer, found unused) {
	for _, build := range found.remove {
		note := ""
		if !build.Recorded {
			note = "  " + utils.StyleWarning("(no registry recorded)")
		}
		fmt.Fprintf(w, "remove  %s  %s%s\n  %s\n", keptAddress(build), units.FormatSize(build.Size), note, keptFile(build))
	}
	for i, build := range found.held {
		fmt.Fprintf(w, "keep    %s: %v\n  %s\n", keptAddress(build), found.causes[i], keptFile(build))
	}
}

// removeBuilds removes each build, and fails when one could not be.
func removeBuilds(builds []project.KeptBuild) error {
	removed := 0
	var freed int64
	for _, build := range builds {
		if err := (store.Entry{Candidate: build.Candidate}).Remove(); err != nil {
			utils.PrintWarning("Kept %s: %v", keptAddress(build), err)
			continue
		}
		removed++
		freed += build.Size
	}
	if removed > 0 {
		utils.PrintSuccess("Removed %s, %s freed.", utils.Count(removed, "overlay"), units.FormatSize(freed))
	}
	if removed < len(builds) {
		return fmt.Errorf("%d of %s not removed", len(builds)-removed, utils.Count(len(builds), "overlay"))
	}
	return nil
}

// keptFile is the file of a build the project keeps, from the working directory.
func keptFile(build project.KeptBuild) string { return utils.StyleDim(utils.WorkingPath(build.Path)) }
