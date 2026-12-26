package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var helperAvailCmd = &cobra.Command{
	Use:     "avail [flags] [terms...]",
	Aliases: []string{"av"},
	Short:   "List the helpers the sources offer",
	Long: `List the helpers the sources offer.

- added: you have it.
- newer: you added it, and a newer copy is offered.
- needs CNT 1.2.0: that copy needs CondaTainer 1.2.0 or newer.
- On a terminal, a long description is cut to fit.

` + searchSyntaxHint,
	Example: `  condatainer helper avail
  condatainer helper avail server
  condatainer helper avail --source lab`,
	SilenceUsage: true,
	PreRunE: func(cmd *cobra.Command, args []string) error {
		return config.SelectSources(helperSources)
	},
	RunE: runHelperAvail,
}

func init() {
	sourceFlag(helperAvailCmd)
}

var (
	errNoHelpers      = errors.New("no helpers available")
	errNoHelpersMatch = errors.New("no helpers match")
)

func runHelperAvail(cmd *cobra.Command, args []string) error {
	refuseInsideJob(cmd)
	return listOffers(cmd.Context(), args)
}

// listOffers prints the helpers the sources offer that match terms.
func listOffers(ctx context.Context, terms []string) error {
	offers, err := helper.RefreshRemoteMetadata(ctx, false, os.Stdout)
	if err != nil {
		return fmt.Errorf("failed to read helper indexes: %w", err)
	}
	plan, err := helper.PlanUpgradeWith(offers, "", nil)
	if err != nil {
		return err
	}
	query := NewSearchQuery(normalizeFilters(terms), nil)
	var rows []availRow
	for name, e := range offers {
		if query.MatchesOrAliasWithText(name, "", e.Description) {
			rows = append(rows, availRow{name: name, status: availStatus(name, e, plan), description: e.Description})
		}
	}
	if len(rows) == 0 {
		if len(terms) == 0 {
			return errNoHelpers
		}
		return errNoHelpersMatch
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].name < rows[j].name })
	writeAvail(os.Stdout, rows, writerWidth(os.Stdout))
	return nil
}

// availRow is one offered helper.
type availRow struct{ name, status, description string }

// availMinDescription is the least a description is cut to, so a narrow terminal still says what a helper is.
const availMinDescription = 20

// writeAvail prints the name, status and description of each row in columns.
//   - The status column is as wide as its longest value, and is left out when every one is blank.
//   - A description is cut to fit width, the terminal's. A width of 0 cuts nothing.
func writeAvail(w io.Writer, rows []availRow, width int) {
	names, statuses := 0, 0
	for _, r := range rows {
		names = max(names, len(r.name))
		statuses = max(statuses, len(r.status))
	}
	for _, r := range rows {
		line := fmt.Sprintf("  %-*s", names, r.name)
		if statuses > 0 {
			line += fmt.Sprintf("  %-*s", statuses, r.status)
		}
		if r.description != "" {
			description := r.description
			if width > 0 {
				description = utils.CutText(description, max(width-len(line)-2, availMinDescription))
			}
			line += "  " + description
		}
		fmt.Fprintln(w, strings.TrimRight(line, " "))
	}
}

// availStatus says whether an offered helper is added, and what its newer copy needs.
//   - plan has one item for each directory that holds the helper. A copy to replace outranks the rest.
func availStatus(name string, offer helper.RemoteScriptEntry, plan []helper.UpgradeItem) string {
	added, tooNew := false, false
	for _, item := range plan {
		if item.Name != name {
			continue
		}
		switch item.Action {
		case helper.UpgradeReplace, helper.UpgradeUnwritable:
			return "newer"
		case helper.UpgradeNewer:
			tooNew = true
		}
		added = true
	}
	need := offer.TooNew()
	switch {
	case tooNew:
		return "newer needs CNT " + need
	case added:
		return "added"
	case need != "":
		return "needs CNT " + need
	}
	return ""
}
