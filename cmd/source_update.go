package cmd

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/condatainer/condatainer/internal/catalog/source"
	"github.com/condatainer/condatainer/internal/catalog/source/upstream"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var sourceUpdateCmd = &cobra.Command{
	Use:   "update [flags] <path>...",
	Short: "Update the versions a source lists",
	Long: `Look up new versions for each recipe and helper script, and write them in.

The path is a source root folder, a subfolder, or a file.

An #AUTOUPDATE: line names what to update and where its versions come from:
  #AUTOUPDATE: ph.version source=github query=owner/repo regex=@version

Which versions a line lists:
- A listed version that is gone from its source is removed, with a warning.
- keep=20 on the line lists only the newest 20 versions.
- A line adding more versions than --max-new, and than it lists, is refused.
- A built-in regex=, such as @version, and source=dep have no such limit.

A line that fails is left as written, and the others go on.
Set GITHUB_TOKEN for a higher GitHub request limit.

Exit status:
- Exits 1 when every line fails.
- With --strict, exits 1 when any line fails.
- With --strict, exits 1 when a listed version is gone from its source.`,
	Example: `  condatainer source update --dry-run .
  condatainer source update .
  condatainer source update recipes/star
  condatainer source update --max-new 40 .
  condatainer source update --check .`,
	Args:         cobra.MinimumNArgs(1),
	SilenceUsage: true,
	RunE:         runSourceUpdate,
}

var (
	sourceUpdateKind   string
	sourceUpdateCheck  bool
	sourceUpdateDryRun bool
	sourceUpdateStrict bool
	sourceUpdateMaxNew int
)

func init() {
	addKindFlag(sourceUpdateCmd, &sourceUpdateKind, source.KindBuild, source.KindHelper)
	sourceUpdateCmd.Flags().BoolVar(&sourceUpdateCheck, "check", false, "Only check the lines: no network, nothing written")
	sourceUpdateCmd.Flags().BoolVar(&sourceUpdateDryRun, "dry-run", false, "Report what would change, and write nothing")
	sourceUpdateCmd.Flags().BoolVar(&sourceUpdateStrict, "strict", false, "Exit 1 on a failed line or a lost version")
	sourceUpdateCmd.Flags().IntVar(&sourceUpdateMaxNew, "max-new", source.DefaultMaxNew, "Most new versions a line may add at once")
	sourceUpdateCmd.MarkFlagsMutuallyExclusive("check", "dry-run")
	sourceUpdateCmd.MarkFlagsMutuallyExclusive("check", "strict")
	sourceUpdateCmd.MarkFlagsMutuallyExclusive("check", "max-new")
}

func runSourceUpdate(cmd *cobra.Command, args []string) error {
	if sourceUpdateMaxNew < 1 {
		return fmt.Errorf("--max-new must be 1 or more")
	}
	out := cmd.OutOrStdout()
	if sourceUpdateCheck {
		res, err := source.CheckUpdates(args, source.Kind(sourceUpdateKind))
		if err != nil {
			return err
		}
		printSourceFindings(out, res.Findings)
		if n := res.Errors(); n > 0 {
			return fmt.Errorf("%s in %s", utils.Count(n, "problem"), utils.Count(res.Checked, "file"))
		}
		result := "no problem"
		if n := len(res.Findings); n > 0 {
			result = utils.Count(n, "warning")
		}
		if res.Lines == 0 && len(res.Findings) == 0 {
			printNoUpdateLines(res.Checked)
			return nil
		}
		utils.PrintMessage("Checked %s in %s: %s", utils.Count(res.Lines, "update line"), utils.Count(res.Checked, "file"), result)
		return nil
	}

	client := upstream.New()
	client.GitHubToken = os.Getenv("GITHUB_TOKEN")
	opts := source.UpdateOptions{DryRun: sourceUpdateDryRun, MaxNew: sourceUpdateMaxNew}
	res, err := source.Update(cmd.Context(), args, source.Kind(sourceUpdateKind), opts, client)
	if err != nil {
		return err
	}
	printSourceFindings(out, res.Edits)
	printSourceFindings(out, res.Findings)
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		printAnnotations(out, res.Findings)
	}
	if res.Lines == 0 && len(res.Findings) == 0 {
		printNoUpdateLines(res.Checked)
		return nil
	}
	changed := "Updated"
	if sourceUpdateDryRun {
		changed = "Would update"
	}
	utils.PrintMessage("%s %d of %s; %s, %d failed", changed, len(res.Changed), utils.Count(res.Checked, "file"), utils.Count(res.Lines, "update line"), res.Failed)
	switch {
	case res.Lines > 0 && res.Failed-res.Partial == res.Lines:
		return fmt.Errorf("every update line failed")
	case sourceUpdateStrict && (res.Failed > 0 || res.Lost > 0):
		return fmt.Errorf("%s failed; %s gone from the source", utils.Count(res.Failed, "update line"), utils.Count(res.Lost, "listed version"))
	}
	return nil
}

// printNoUpdateLines says that nothing asks for an update, which is no failure.
func printNoUpdateLines(files int) {
	utils.PrintMessage("Checked %s: no #AUTOUPDATE: line", utils.Count(files, "file"))
}

func printSourceFindings(out io.Writer, found []source.Finding) {
	for _, f := range found {
		fmt.Fprintln(out, f)
	}
}

// printAnnotations writes each finding as a GitHub Actions warning, which the page of a run lists.
func printAnnotations(out io.Writer, found []source.Finding) {
	// A message holds text from an upstream, so nothing in it may start a command of its own.
	message := strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A")
	property := strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A", ":", "%3A", ",", "%2C")
	for _, f := range found {
		fmt.Fprintf(out, "::warning file=%s,line=%d::%s\n", property.Replace(f.File), f.Line, message.Replace(f.Message))
	}
}
