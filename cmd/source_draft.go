package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/condatainer/condatainer/internal/catalog/source/autoupdate"
	"github.com/condatainer/condatainer/internal/catalog/source/draft"
	"github.com/condatainer/condatainer/internal/catalog/source/upstream"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
	"github.com/spf13/cobra"
)

var sourceDraftCmd = &cobra.Command{
	Use:   "draft [flags] <project>",
	Short: "Write a recipe for an app from its project",
	Long: `Write a recipe for an app that ships as an archive or a program.

The project is one of:
  https://<site>/<owner>/<name>  GitHub|GitLab|Codeberg|Gitea
  npm:<package>

It reads the latest release and writes <name>-template.

- In a source root folder, the recipe goes into recipes/.
- In any other folder, it goes into that folder.
- An existing recipe is never overwritten.
- Set GITHUB_TOKEN for a higher GitHub request limit.`,
	Example: `  condatainer source draft https://github.com/BurntSushi/ripgrep
  condatainer source draft https://github.com/cli/cli -n gh
  condatainer source draft https://github.com/etcd-io/etcd --bin 'etcdc*'
  condatainer source draft npm:@anthropic-ai/claude-code`,
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,
	RunE:         runSourceDraft,
}

var (
	sourceDraftName   string
	sourceDraftOutput string
	sourceDraftAsset  []string
	sourceDraftBin    []string
)

func init() {
	f := sourceDraftCmd.Flags()
	f.StringVarP(&sourceDraftName, "name", "n", "", "Name of the app (default: the project's)")
	f.StringVarP(&sourceDraftOutput, "output", "o", ".", "Folder to write to")
	f.StringArrayVar(&sourceDraftAsset, "asset", nil, "Release file to use, one per CPU (repeatable)")
	f.StringSliceVar(&sourceDraftBin, "bin", nil, "Programs to put on PATH, e.g. app,'t*' (default all)")
}

func runSourceDraft(cmd *cobra.Command, args []string) error {
	project, err := draft.ParseProject(args[0])
	if err != nil {
		return err
	}
	name := sourceDraftName
	if name == "" {
		name = project.Name()
	}
	target, err := draft.Target(sourceDraftOutput, name)
	if err != nil {
		return err
	}
	scratch, err := config.EnsureTmpDir()
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(scratch, "cnt-draft-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir) //nolint:errcheck

	ctx := cmd.Context()
	client := upstream.New()
	client.GitHubToken = os.Getenv("GITHUB_TOKEN")
	d, err := draft.Make(ctx, client, project, draft.Options{
		Name: name, Asset: sourceDraftAsset, Bin: sourceDraftBin, Dir: dir,
		Download: func(ctx context.Context, a upstream.Asset, path string) error {
			size := ""
			if a.Size > 0 {
				size = " (" + units.FormatSize(a.Size) + ")"
			}
			utils.PrintMessage("Downloading %s%s", a.Name, size)
			return utils.DownloadFile(ctx, a.URL, path)
		},
	})
	if err != nil {
		return err
	}
	if err := writeDraft(target, d.Text); err != nil {
		return err
	}

	for _, warning := range append(d.Warnings, condaHas(ctx, client, name, conda.Channels())...) {
		utils.PrintWarning("%s", warning)
	}
	for _, f := range d.Files {
		utils.PrintMessage("%s: %s", f.Arch, f.Name)
	}
	printPrograms(name+"/"+d.Version, d.Programs, d.Renamed)
	utils.PrintSuccess("Wrote %s for %s/%s", target, name, d.Version)
	return nil
}

// writeDraft writes a new recipe, and makes the folders it goes in. A file that is there is an error.
func writeDraft(path, text string) error {
	if err := utils.MkdirAllShared(filepath.Dir(path)); err != nil {
		return err
	}
	f, err := utils.CreateFileNew(path)
	if err != nil {
		return err
	}
	_, err = io.WriteString(f, text)
	return errors.Join(err, f.Close())
}

// condaHas says that the first of channels with a package called name has it, since an app that Conda has needs a reason for a recipe. It also says when a channel could not be asked.
func condaHas(ctx context.Context, c *upstream.Client, name string, channels []string) []string {
	var said []string
	for _, channel := range channels {
		found, err := c.Versions(ctx, autoupdate.Update{Source: "conda", Query: channel + "::" + name})
		var status *upstream.StatusError
		switch {
		case errors.As(err, &status) && status.Code == 404:
		case err != nil:
			said = append(said, fmt.Sprintf("cannot check whether %s has %s: %v", channel, name, err))
		case len(found.Values) > 0:
			newest := slices.MaxFunc(found.Values, utils.CompareVersions)
			return append(said, fmt.Sprintf("%s %s is on %s, so it may not need a recipe", name, newest, channel))
		}
	}
	return said
}
