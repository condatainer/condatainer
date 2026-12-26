package cmd

import (
	"errors"
	"fmt"
	"strings"

	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

func newProjectUnpinCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "unpin [flags] <request>",
		Short: "Remove a pin no script declares",
		Long: `Remove a pin that no script declares.

- To drop any other pin, remove the lines naming it and run ` + "`project lock`" + `.
- The overlay file itself is never deleted.`,
		Example: `  condatainer project unpin overlays/env.sqf
  condatainer project unpin ubuntu24/build-essential`,
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := projectRoot(true)
			if err != nil {
				return err
			}
			l, held, err := lock.LoadForWrite(cmd.Context(), root)
			if err != nil {
				return err
			}
			defer held.Close() //nolint:errcheck
			if _, named := l.Pins["base"]; !named && strings.TrimSuffix(args[0], ":") == "base" {
				return errors.New("the base cannot be unpinned; `condatainer project set-distro` changes it")
			}
			request, err := typedRequest(root, l, args[0])
			if err != nil {
				return err
			}
			if request, err = lock.CanonicalRequest(request); err != nil {
				return err
			}
			entry, pinned := l.Pins[request]
			if !pinned {
				return fmt.Errorf("nothing pins %s", request)
			}
			if !entry.Manual && declaredByAScript(root, request) {
				return fmt.Errorf("%s is a dependency of a script; remove it there and run `condatainer project lock`", request)
			}

			before, _ := lock.Verify(root, l)
			delete(l.Pins, request)
			after, _ := before.Recheck(root, l)
			if err := lock.PublishVerified(root, l, after); err != nil {
				return err
			}

			utils.PrintSuccess("Unpinned %s", request)
			if destination, ok := strings.CutPrefix(request, lock.PathPrefix); ok {
				utils.PrintMessage("  %s is left where it is", destination)
			}
			return nil
		},
	}
	return cmd
}
