package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/project/orchestrate"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

func newProjectSelectDistroCmd() *cobra.Command {
	var useDefault bool
	cmd := &cobra.Command{
		Use:   "set-distro [flags] [distro[@identity]] [identity]",
		Short: "Choose the distro this project uses as its base",
		Long: `Choose the distro whose base image is this project's container root.

Which image:
- It overrides the configured default_distro for this project.
- An identity picks one installed build. Without it, the first found is used.
- --default removes the override and goes back to default_distro.

What changes:
- Changing from another distro asks first. Use --yes to skip the question.
- Refused while other overlays of the old distro are pinned, such as R.
- Environments and scripts are not changed.`,
		Example: `  condatainer project set-distro ubuntu22
  condatainer project set-distro ubuntu22@b4f7d6e
  condatainer project set-distro ubuntu22 b4f7d6e
  condatainer project set-distro ubuntu22/base@b4f7d6e
  condatainer project set-distro --default`,
		Args:         cobra.MaximumNArgs(2),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if useDefault == (len(args) > 0) {
				return fmt.Errorf("give exactly one of a distro or --default")
			}
			distro, identity, err := parseDistroArgs(args)
			if err != nil {
				return err
			}
			root, err := projectRoot(true)
			if err != nil {
				return err
			}
			before, err := lock.Load(root)
			if err != nil {
				return err
			}
			target := config.ResolvedDefaultDistro()
			if !useDefault {
				target = distro
			}
			standing := &project.Standing{Root: root, Lock: before}
			if err := checkDistroPins(before, standing.SelectedDistro(), target); err != nil {
				return err
			}
			// Refused before the question, so no one agrees to a change that cannot be made.
			if err := lock.CheckDistro(root, target, identity, lock.PinOptions{}); err != nil {
				return err
			}
			if err := confirmDistroChange(cmd.Context(), cmd.ErrOrStderr(), standing.SelectedDistro(), target); err != nil {
				return err
			}
			current, held, err := lock.LoadForWrite(cmd.Context(), root)
			if err != nil {
				return err
			}
			defer held.Close() //nolint:errcheck
			var pinned *lock.Pinned
			if useDefault {
				pinned, err = lock.UseDefaultDistro(root, current, config.ResolvedDefaultDistro(), lock.PinOptions{})
			} else {
				pinned, err = lock.SelectDistro(root, current, distro, identity, lock.PinOptions{})
			}
			if err != nil {
				return err
			}
			orchestrate.RecordUpstream(cmd.Context(), root, current, pinned)
			if err := lock.Publish(root, current); err != nil {
				return err
			}

			build := buildAt(root, pinned.Name, pinned.Identity, pinned.Path)
			if useDefault {
				utils.PrintSuccess("Base reset to the default distro: %s", build)
			} else {
				utils.PrintSuccess("Base set to %s", build)
			}
			for _, other := range pinned.Others {
				utils.PrintMessage("  also installed: %s", buildAt(root, other.Name, other.Identity, other.Path))
			}
			if len(pinned.Others) > 0 {
				utils.PrintHint("Pick one with `condatainer project set-distro %s <identity>`.", target)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&useDefault, "default", false, "Remove the override and use the configured default_distro")
	return cmd
}

// parseDistroArgs reads `distro`, `distro@identity` or `distro identity`, where distro may be written `distro/base` as `store list` shows it.
//   - With no argument it returns empty values.
func parseDistroArgs(args []string) (distro, identity string, err error) {
	if len(args) == 0 {
		return "", "", nil
	}
	distro, identity, joined := strings.Cut(args[0], "@")
	distro = strings.TrimSuffix(distro, "/base")
	switch {
	case distro == "":
		return "", "", fmt.Errorf("give a distro, such as ubuntu22")
	case joined && identity == "":
		return "", "", fmt.Errorf("%q has no identity after @", args[0])
	case len(args) == 2 && joined:
		return "", "", fmt.Errorf("give the identity once: %s@<identity> or %s <identity>", distro, distro)
	case len(args) == 2:
		identity = args[1]
	}
	return distro, identity, nil
}

// errDistroPinned is the refusal to move the base away from a distro that other pins still name.
var errDistroPinned = errors.New("other overlays of the distro are pinned")

// checkDistroPins refuses to move the base from one distro to another while the project pins other overlays of the first, and lists them.
func checkDistroPins(l *lock.Lock, from, to string) error {
	if from == "" || from == to {
		return nil
	}
	var pinned strings.Builder
	for _, key := range l.Requests() {
		if strings.HasPrefix(key, from+"/") {
			pinned.WriteString("\n  ")
			pinned.WriteString(key)
		}
	}
	if pinned.Len() == 0 {
		return nil
	}
	return fmt.Errorf("the base stays on %s: %w%s", from, errDistroPinned, pinned.String())
}

// errDistroChangeDeclined is the refusal when the user does not confirm a change of distro.
var errDistroChangeDeclined = fmt.Errorf("the distro was not changed")

// confirmDistroChange asks before a project's base moves from one distro to another.
//   - It asks nothing when there is no base yet or the distro stays the same.
//   - --yes answers yes. Input that has ended answers no.
func confirmDistroChange(ctx context.Context, w io.Writer, from, to string) error {
	if from == "" || from == to {
		return nil
	}
	utils.PrintWarning("Changing the base from %s to %s.", from, to)
	fmt.Fprintf(w, "  Environments built for %s may stop working.\n", from)
	if utils.ShouldAnswerYes() || utils.Confirm(ctx, w, "Change the distro? [y/N]: ") {
		return nil
	}
	return errDistroChangeDeclined
}
