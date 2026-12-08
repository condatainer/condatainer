package cmd

import (
	"fmt"

	"github.com/condatainer/condatainer/internal/catalog/source"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var sourceFormatCmd = &cobra.Command{
	Use:   "format [flags] <path>...",
	Short: "Lay out the header block of the files of a source",
	Long: `Lay out the header block of each recipe and helper script.

The path is a source root folder, a subfolder, or a file.
Only header layout changes. A comment above a header moves with it.`,
	Example: `  condatainer source format .
  condatainer source format --check .
  condatainer source format recipes/star`,
	Args:         cobra.MinimumNArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		kind, err := source.ParseKind(sourceFormatKind)
		if err != nil {
			return err
		}
		res, err := source.Format(args, kind, sourceFormatCheck)
		if err != nil {
			return err
		}
		for _, f := range res.Findings {
			fmt.Fprintln(cmd.OutOrStdout(), f)
		}
		for _, path := range res.Changed {
			fmt.Fprintln(cmd.OutOrStdout(), path)
		}
		unread := ""
		if n := len(res.Findings); n > 0 {
			unread = fmt.Sprintf("%d header(s) cannot be read", n)
		}
		switch {
		case sourceFormatCheck && len(res.Changed) > 0:
			return fmt.Errorf("%d of %d file(s) need formatting%s", len(res.Changed), res.Checked, withNote("; ", unread))
		case len(res.Changed) > 0:
			utils.PrintMessage("Formatted %d of %d file(s)%s", len(res.Changed), res.Checked, withNote("; ", unread))
		case unread != "":
			utils.PrintMessage("Checked %d file(s): %s", res.Checked, unread)
		default:
			utils.PrintMessage("Checked %d file(s): already formatted", res.Checked)
		}
		return nil
	},
}

// withNote joins note to a message after sep, or gives nothing when there is no note.
func withNote(sep, note string) string {
	if note == "" {
		return ""
	}
	return sep + note
}

var (
	sourceFormatKind  string
	sourceFormatCheck bool
)

func init() {
	addKindFlag(sourceFormatCmd, &sourceFormatKind, "build", "helper")
	sourceFormatCmd.Flags().BoolVar(&sourceFormatCheck, "check", false, "Write nothing, and list the files that would change")
}
