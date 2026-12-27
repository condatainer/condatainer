package cmd

import (
	"strings"

	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/project/publish"
	"github.com/condatainer/condatainer/internal/registry"
	"github.com/condatainer/condatainer/internal/registry/coord"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

func newProjectRegistrySetCmd() *cobra.Command {
	var audience, codeURL string
	cmd := &cobra.Command{
		Use:   "set [flags] <host>/<owner>/<repo>",
		Short: "Set the repository to publish to",
		Long: `Record the repository that ` + "`condatainer project registry push`" + ` publishes to.

- Give a repository with no tag or digest. Every overlay goes into it.
- A public registry does not take an overlay that says #REDISTRIBUTE: no.
  - It takes an app built from a recipe only with #REDISTRIBUTE: yes.
- --audience does not limit who can download. Set that on the website.`,
		Example:      `  condatainer project registry set ghcr.io/my-lab/rnaseq-2026/cnt --audience restricted`,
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
			destination, err := coord.NormalizeRepository(args[0])
			if err != nil {
				return err
			}
			previous := l.OCI
			l.OCI = lock.OCI{
				Push:     destination,
				Audience: audience,
			}
			fromOrigin, originPort := false, false
			if cmd.Flags().Changed("code-url") {
				l.Source = strings.TrimSpace(codeURL)
			} else if l.Source == "" {
				// Derived once and recorded, never re-derived at push time: two
				// collaborators with different remote spellings would otherwise
				// publish two different annotations for one project.
				l.Source, originPort = publish.OriginURL(cmd.Context(), root)
				fromOrigin = l.Source != ""
			}
			if err := lock.Publish(root, l); err != nil {
				l.OCI = previous
				return err
			}

			utils.PrintSuccess("Publishing to %s", l.OCI.Push)
			utils.PrintMessage("  audience %s", audienceOrDefault(l.OCI.Audience))
			switch {
			case l.Source != "":
				utils.PrintMessage("  source   %s", l.Source)
				if fromOrigin {
					utils.PrintNote("The source was taken from the origin remote. Pass --code-url to use another.")
				}
			case originPort:
				utils.PrintNote("The origin remote names a port. Pass --code-url to record the source.")
			default:
				utils.PrintMessage("  no repository URL was derived from origin; pass --code-url to record one")
			}
			return nil
		},
	}
	audience = string(registry.Public)
	choiceFlag(cmd, &audience, "audience", "", registry.Audiences, "Declare who can download from the registry", "")
	cmd.Flags().StringVar(&codeURL, "code-url", "", "Code repository URL that published packages link to (default: origin remote)")
	return cmd
}
