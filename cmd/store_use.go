package cmd

import (
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

func newStoreUseCmd() *cobra.Command {
	var identity, layer string
	var jsonOutput bool
	cmd := &cobra.Command{
		Use:   "use [flags] -l <layer> <name>@<identity>",
		Short: "Make one build the default for its name in a layer",
		Long: `Make one build the one that a plain name gives in a layer.

- The build must be in that layer. ` + "`store add`" + ` copies one there.
- The build that held the plain name moves into the store.
- Files are only renamed. Every build stays reachable.`,
		Example: `  condatainer store use star/2.7.11b@9f2c1ab -l user
  condatainer store use star/2.7.11b --identity 9f2c1ab -l cnt-root`,
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			name, query, err := splitStoreAddress(args[0], identity)
			if err != nil {
				return err
			}
			dirs, err := requiredLayerDirs(layer)
			if err != nil {
				return err
			}
			result, err := store.Promote(name, query, dirs)
			if err != nil {
				return inLayer(dirs, err)
			}
			if jsonOutput {
				return report.Write(cmd.OutOrStdout(), promotionDoc(result))
			}
			reportPromotion(result)
			return nil
		},
	}
	cmd.Flags().StringVar(&identity, "identity", "", "Complete identity or unambiguous digest prefix")
	storeLayerFlag(cmd, &layer, "Required layer")
	jsonFlag(cmd.Flags(), &jsonOutput)
	return cmd
}

// promotionDoc is the document of a promotion that was made. Each demoted build
// is described where it is.
func promotionDoc(result store.Promotion) *report.Promotion {
	doc := &report.Promotion{
		Overlay:        storedRecord(result.Promoted),
		Shadows:        result.Shadows,
		AlreadyCurrent: result.AlreadyFlat,
		Outcome:        report.OutcomeDone,
	}
	if result.AlreadyFlat {
		doc.Outcome = report.OutcomeSkipped
	}
	if result.ShadowedBy.Path != "" {
		doc.ShadowedBy = result.ShadowedBy.Path
	}
	for _, demoted := range result.Demoted {
		doc.Demoted = append(doc.Demoted, storedRecord(demoted))
	}
	return doc
}

// reportPromotion prints builds by address and layer. A build has one place in its layer.
func reportPromotion(result store.Promotion) {
	address := utils.StyleName(storeAddress(result.Promoted))
	layer := config.LayerOfPath(result.Promoted.Path)
	if result.AlreadyFlat {
		utils.PrintSuccess("%s is already the default in the %s layer.", address, layer)
	} else {
		utils.PrintSuccess("%s is now the default in the %s layer.", address, layer)
	}
	for _, demoted := range result.Demoted {
		utils.PrintMessage("  %s moved to the store.", storeAddress(demoted))
	}
	if result.ShadowedBy.Path != "" {
		utils.PrintNote("%s still resolves to %s%s.", result.Name, storeAddress(result.ShadowedBy), config.LayerNote(result.ShadowedBy.Path))
	}
}
