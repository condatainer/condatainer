package cmd

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/condatainer/condatainer/internal/image/freeze"
	"github.com/condatainer/condatainer/internal/image/tool"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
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
- Conda and definition builds have no payload key. --payload marks them so.`,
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
			total := len(report.Candidates) + len(report.Issues)
			if total == 0 {
				utils.PrintMessage("No store entries to check.")
				return nil
			}
			var verify func(string) error
			if payload {
				verify = func(path string) error { return freeze.VerifyPayload(cmd.Context(), path) }
			}
			failed := printValidation(report, verify)
			if err := cmd.Context().Err(); err != nil {
				return err
			}
			if failed != 0 {
				return fmt.Errorf("%d of %s failed validation", failed, utils.Count(total, "entry"))
			}
			utils.PrintSuccess("%s checked, no problems found.", utils.Count(total, "entry"))
			return nil
		},
	}
	cmd.Flags().BoolVar(&payload, "payload", false, "Also check file contents (reads every entry)")
	storeLayerFlag(cmd, &layer, "Limit to a layer")
	return cmd
}

// printValidation prints a row per entry, grouped by images directory, and
// returns how many failed. Each row is printed as soon as its entry is checked.
//   - verify checks the payload at a path. Nil skips that check.
//   - An entry that cannot be verified is a warning with its path, since its address cannot be trusted.
func printValidation(found store.Report, verify func(path string) error) int {
	width := 0
	for _, candidate := range found.Candidates {
		width = max(width, len(storeAddress(candidate)))
	}
	failed, root := len(found.Issues), ""
	for _, candidate := range found.Candidates {
		status := "ok"
		if verify != nil {
			err := verify(candidate.Path)
			if errors.Is(err, context.Canceled) {
				return failed
			}
			var ok bool
			if status, ok = payloadStatus(err); !ok {
				failed++
			}
		}
		if candidate.Root != root {
			if root != "" {
				fmt.Println()
			}
			root = candidate.Root
			fmt.Println(dirHeader(root))
		}
		pad := strings.Repeat(" ", width-len(storeAddress(candidate)))
		fmt.Println(candidate.Name + utils.StyleDim("@"+shortDigest(candidate.Identity)) + pad + "  " + status)
	}
	for _, issue := range found.Issues {
		utils.PrintWarning("%s cannot be verified: %s", issue.Path, issue.Error)
	}
	return failed
}

// payloadStatus words the result of a payload check, and says whether the entry passes.
func payloadStatus(err error) (status string, ok bool) {
	switch {
	case err == nil:
		return "ok", true
	case errors.Is(err, freeze.ErrNoPayloadKey):
		return "ok, no payload key", true
	case errors.Is(err, freeze.ErrPayloadMismatch):
		return utils.StyleError(freeze.ErrPayloadMismatch.Error()), false
	case errors.Is(err, tool.ErrCorrupt):
		return utils.StyleError("damaged"), false
	}
	return utils.StyleError("payload not checked") + ": " + err.Error(), false
}

// scanToValidate reads the store entries an address names in dirs, or in every
// layer when dirs is nil: every entry when it is empty, the builds of a name, or
// the one build of <name>@<identity>. An address that names no entry is an error.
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
	sortStoreList(report.Candidates)
	return report, nil
}
