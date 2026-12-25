package cmd

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/condatainer/condatainer/internal/image/freeze"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/spf13/cobra"
)

func newStoreValidateCmd() *cobra.Command {
	var payload bool
	var layer string
	cmd := &cobra.Command{
		Use:   "validate [flags] [<name>[@<identity>]]",
		Short: "Check that every entry matches its identity",
		Long: `Check that every entry still matches the identity it is filed under.

- Give a name to check only its builds, or an address to check one.
- It prints one line per entry, and fails if any entry does not match.
- --payload needs squashfuse and apptainer.
- Conda and definition builds have no payload key, so --payload skips them.`,
		Example: `  condatainer store validate
  condatainer store validate star/2.7.11b
  condatainer store validate star/2.7.11b@9f2c1ab --payload`,
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			address := ""
			if len(args) == 1 {
				address = args[0]
			}
			dirs, err := storeLayerDirs(layer)
			if err != nil {
				return err
			}
			report, err := scanToValidate(address, dirs)
			if err != nil {
				return err
			}
			for _, candidate := range report.Candidates {
				if payload {
					if err := freeze.VerifyPayload(cmd.Context(), candidate.Path); err != nil && !errors.Is(err, freeze.ErrNoPayloadKey) {
						report.Issues = append(report.Issues, store.Issue{Path: candidate.Path, Error: err.Error()})
						continue
					}
				}
				fmt.Fprintf(os.Stdout, "ok\t%s\t%s\n", store.FormatKeyRef(candidate.Identity), candidate.Path)
			}
			for _, issue := range report.Issues {
				fmt.Fprintf(os.Stderr, "invalid\t%s\t%s\n", issue.Path, issue.Error)
			}
			if len(report.Issues) != 0 {
				return fmt.Errorf("store validation failed for %s", entryCount(len(report.Issues)))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&payload, "payload", false, "Also check each entry's file contents (reads the whole store)")
	storeLayerFlag(cmd, &layer, "Limit to a layer")
	return cmd
}

// scanToValidate reads the store entries an address names in dirs, or in every layer when dirs is nil: every entry when it
// is empty, the builds of a name, or the one build of <name>@<identity>. An
// address that names no entry is an error.
func scanToValidate(address string, dirs []string) (store.Report, error) {
	name, query := address, store.IdentityQuery{}
	if strings.Contains(address, "@") {
		var err error
		if name, query, err = splitStoreAddress(address, ""); err != nil {
			return store.Report{}, err
		}
	}
	report := store.Scan(store.ScanOptions{Dirs: dirs, Name: name, Stored: true, Uncached: true})
	if query.SHA256 != "" {
		report = report.Select(query)
	}
	if address != "" && len(report.Candidates)+len(report.Issues) == 0 {
		return store.Report{}, inLayer(dirs, fmt.Errorf("no store entry matches %s", address))
	}
	store.SortReport(&report)
	return report, nil
}
