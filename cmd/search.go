package cmd

import (
	"errors"
	"fmt"
	"strings"

	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/utils"

	"github.com/spf13/cobra"
)

var searchJSON bool
var searchFuzzy bool
var searchChannels []string
var searchLimit int

var searchCmd = &cobra.Command{
	Use:   "search [flags] <package>",
	Short: "Search Conda packages on anaconda.org",
	Long: `Show the versions of a Conda package on anaconda.org.

- The full name is needed, in any letter case. --fuzzy takes a part of it.
- Only the configured channels are searched.`,
	Example: `  condatainer search samtools              # This package
  condatainer search samtools -c bioconda
  condatainer search -f samtool            # Similar names
  condatainer search -f samtool -l 200     # Ask for more results`,
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,
	RunE:         runSearch,
}

func init() {
	rootCmd.AddCommand(searchCmd)
	jsonFlag(searchCmd.Flags(), &searchJSON)
	searchCmd.Flags().BoolVarP(&searchFuzzy, "fuzzy", "f", false, "List every package with a similar name")
	searchCmd.Flags().StringArrayVarP(&searchChannels, "channel", "c", nil, "Search this channel instead (repeatable)")
	searchCmd.Flags().IntVarP(&searchLimit, "limit", "l", 100, "Results --fuzzy asks for (max 1000)")
}

var (
	errNoCondaPackages = errors.New("no packages found")
	errLimitNeedsFuzzy = errors.New("--limit needs --fuzzy")
	errSearchLimit     = fmt.Errorf("--limit must be from 1 to %d", conda.MaxSearchLimit)
)

func platformSupported(platform string, platforms []string) bool {
	for _, p := range platforms {
		if p == platform || p == "noarch" {
			return true
		}
	}
	return false
}

func runSearch(cmd *cobra.Command, args []string) error {
	query := args[0]
	if cmd.Flags().Changed("limit") && !searchFuzzy {
		return errLimitNeedsFuzzy
	}
	if searchLimit < 1 || searchLimit > conda.MaxSearchLimit {
		return errSearchLimit
	}
	channels := conda.Channels()
	if len(searchChannels) > 0 {
		channels = searchChannels
	}

	results, capped, err := conda.SearchCondaPackages(cmd.Context(), query, channels, searchFuzzy, searchLimit)
	if err != nil {
		return err
	}

	incomplete := ""
	if capped {
		incomplete = fmt.Sprintf("Results may be incomplete: reached the limit of %d.", searchLimit)
		if searchLimit < conda.MaxSearchLimit {
			incomplete += " Use -l to raise it."
		}
	}

	if searchJSON {
		doc := &report.CondaPackages{}
		for _, r := range results {
			doc.Packages = append(doc.Packages, report.CondaPackage{Name: r.Name, Channel: r.Channel,
				Summary: r.Summary, Versions: r.Versions, Platforms: r.Platforms})
		}
		if capped {
			doc.Problems = problemList([]string{incomplete})
		}
		return report.Write(cmd.OutOrStdout(), doc)
	}

	if len(results) == 0 {
		if capped {
			utils.PrintWarning("%s", incomplete)
		}
		return fmt.Errorf("%w for %q in channels: %s", errNoCondaPackages, query, strings.Join(channels, ", "))
	}

	currentPlatform := conda.CurrentCondaPlatform()
	for i, r := range results {
		if i > 0 {
			fmt.Println()
		}
		archSuffix := ""
		if currentPlatform != "" && len(r.Platforms) > 0 {
			hasPlatform, hasNoarch := false, false
			for _, p := range r.Platforms {
				switch p {
				case currentPlatform:
					hasPlatform = true
				case "noarch":
					hasNoarch = true
				}
			}
			var parts []string
			if hasPlatform {
				parts = append(parts, currentPlatform)
			}
			if hasNoarch {
				parts = append(parts, "noarch")
			}
			if len(parts) > 0 {
				archSuffix = " " + ("[" + strings.Join(parts, "/") + "]")
			}
		}
		fmt.Printf("%s (%s)%s\n", utils.StyleName(r.Name), r.Channel, archSuffix)
		if r.Summary != "" {
			fmt.Printf("  %s\n", r.Summary)
		}
		if len(r.Versions) > 0 {
			printWrapped("Versions:", strings.Join(r.Versions, " "), 0)
		}
		if currentPlatform != "" && len(r.Platforms) > 0 && !platformSupported(currentPlatform, r.Platforms) {
			utils.PrintWarning("Package %s is not available for %s", r.Name, currentPlatform)
		}
	}

	if capped {
		utils.PrintWarning("%s", incomplete)
	}
	return nil
}
