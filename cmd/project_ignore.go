package cmd

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

func newProjectIgnoreCmd() *cobra.Command {
	var remove, list bool
	cmd := &cobra.Command{
		Use:   "ignore [flags] <path>...",
		Short: "Leave scripts out of the lock",
		Long: `Leave scripts out of the lock. They stay in git.

- Their #DEP: and #SLOT: lines are not pinned; ` + "`run`" + ` resolves them by name.
- A path is relative to the current directory. A leading / is the project root.
- Quote a wildcard, or the shell expands it first.
- The list is cnt-lock/ignore. A path .gitignore already ignores is not added.`,
		Example: `  condatainer project ignore old_scripts/
  condatainer project ignore 'tmp/*.py'
  condatainer project ignore --list
  condatainer project ignore --remove old_scripts/`,
		SilenceUsage: true,
		Args: func(cmd *cobra.Command, args []string) error {
			if list {
				return cobra.NoArgs(cmd, args)
			}
			return cobra.MinimumNArgs(1)(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProjectIgnore(cmd, args, remove, list)
		},
	}
	cmd.Flags().BoolVar(&remove, "remove", false, "Remove the paths from the list")
	cmd.Flags().BoolVar(&list, "list", false, "List what is left out, and by which file")
	cmd.MarkFlagsMutuallyExclusive("remove", "list")
	return cmd
}

func runProjectIgnore(cmd *cobra.Command, args []string, remove, list bool) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	root, err := projectRoot(true)
	if err != nil {
		return err
	}
	if !list {
		held, err := lock.Hold(cmd.Context(), root)
		if err != nil {
			return err
		}
		defer held.Close() //nolint:errcheck
	}
	stored, err := lock.ReadIgnoreList(root)
	if err != nil {
		return err
	}
	if list {
		return writeIgnored(cmd.OutOrStdout(), root)
	}

	lines := make([]string, len(args))
	for i, arg := range args {
		if lines[i], err = lock.IgnoreLine(root, cwd, arg); err != nil {
			return err
		}
	}
	if remove {
		return removeIgnoreLines(root, stored, lines)
	}
	return addIgnoreLines(root, stored, lines)
}

// writeIgnored writes the table of what the ignore files leave out: a row for each of their lines, how much it matches and the file it is in.
//   - A `.gitignore` line that matches one path is shown as that path.
func writeIgnored(out io.Writer, root string) error {
	rules, err := lock.ListIgnored(root, warnUnreadGitignore)
	if err != nil {
		return err
	}
	if len(rules) == 0 {
		utils.PrintMessage("Nothing is left out.")
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "IGNORED\tMATCHES\tBY")
	for _, rule := range rules {
		what, by := strings.TrimPrefix(rule.Line, "/"), "project ignore"
		if rule.Gitignore != "" {
			by = rule.Gitignore
			if rule.Matches == 1 {
				what = rule.Path
			}
		}
		fmt.Fprintf(tw, "%s\t%d\t%s\n", what, rule.Matches, by)
	}
	return tw.Flush()
}

// ignoredShown is how many of the scripts a new line leaves out are named.
const ignoredShown = 5

func addIgnoreLines(root string, stored, lines []string) error {
	updated := slices.Clone(stored)
	for _, line := range lines {
		if slices.Contains(updated, line) {
			utils.PrintMessage("%s is already in the list", line)
			continue
		}
		if !strings.ContainsAny(line, "*?[") {
			covered, err := lock.IgnoredByGit(root, strings.Trim(line, "/"))
			if err != nil {
				return err
			}
			if covered {
				utils.PrintMessage("%s is already ignored by `.gitignore`", line)
				continue
			}
		}
		matched, err := lock.ScriptsMatching(root, line)
		if err != nil {
			return err
		}
		updated = append(updated, line)
		if len(matched) == 0 {
			utils.PrintWarning("%s added, but it matches no script now", line)
			continue
		}
		utils.PrintSuccess("%s added: %s left out", line, utils.Count(len(matched), "script"))
		for _, script := range matched[:min(len(matched), ignoredShown)] {
			utils.PrintMessage("  %s", script)
		}
		if more := len(matched) - ignoredShown; more > 0 {
			utils.PrintMessage("  and %d more", more)
		}
	}
	if len(updated) == len(stored) {
		return nil
	}
	return lock.WriteIgnoreList(root, updated)
}

func removeIgnoreLines(root string, stored, lines []string) error {
	updated := slices.Clone(stored)
	for _, line := range lines {
		i := slices.Index(updated, line)
		if i < 0 {
			return fmt.Errorf("%s is not in the list; `condatainer project ignore --list` shows it", line)
		}
		updated = slices.Delete(updated, i, i+1)
	}
	if err := lock.WriteIgnoreList(root, updated); err != nil {
		return err
	}
	for _, line := range lines {
		utils.PrintSuccess("%s removed", line)
	}
	return nil
}
