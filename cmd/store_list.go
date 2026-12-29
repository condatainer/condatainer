package cmd

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	artifactcache "github.com/condatainer/condatainer/internal/artifact/cache"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

// equivShownChars is how much of an equivalence key a row shows. It is short so
// that a row with a long name fits 80 columns, and --equiv accepts it.
const equivShownChars = 8

func newStoreListCmd() *cobra.Command {
	var equivalence, layer string
	var jsonOutput bool
	cmd := &cobra.Command{
		Use:     "list [flags] [terms...]",
		Aliases: []string{"ls"},
		Short:   "List every installed build by its address",
		Long: `List every installed build by address, grouped by layer.

A mark after the address says which build it is:
  (no mark)   the plain name resolves to it
  (store)     it is in the store
  (shadowed)  a nearer layer has the same plain name

EQUIV is the start of the build's equivalence key.
Builds of one name with the same key can replace each other.
Those in the store are listed newest first.

` + searchSyntaxHint,
		Example: `  condatainer store list
  condatainer store list star -l user
  condatainer store list star/2.7.11b --equiv 9f2c1ab`,
		SilenceUsage: true,
		RunE: func(_ *cobra.Command, args []string) error {
			dirs, err := storeLayerDirs(layer)
			if err != nil {
				return err
			}
			var found store.Report
			if equivalence != "" {
				if found, err = equivalentBuilds(args, equivalence, dirs); err != nil {
					return err
				}
			} else {
				found = searchBuilds(args, dirs)
			}
			sortStoreList(found.Candidates)
			if jsonOutput {
				return report.Write(os.Stdout, storeListDoc(found))
			}
			switch {
			case len(found.Candidates)+len(found.Issues) > 0:
				printStoreReport(found, resolvedNames())
			case len(args) > 0:
				utils.PrintWarning(noInstalledMatch)
			default:
				utils.PrintMessage("No overlays are installed.")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&equivalence, "equiv", "", "Only builds with this equivalence key; needs a full name")
	storeLayerFlag(cmd, &layer, "Limit to a layer")
	jsonFlag(cmd.Flags(), &jsonOutput)
	return cmd
}

// searchBuilds scans the builds in dirs whose name matches terms, as `list` matches them. Nil dirs is every layer.
func searchBuilds(terms, dirs []string) store.Report {
	filters := normalizeFilters(terms)
	distro := strings.ToLower(projectDefaultDistro())
	var names []string
	if len(filters) > 1 {
		store.Scan(store.ScanOptions{Dirs: dirs, Match: func(name string) bool {
			names = append(names, name)
			return false
		}})
	}
	query := newInstalledQuery(filters, slices.Values(names), distro)
	return store.Scan(store.ScanOptions{Dirs: dirs, Match: func(name string) bool {
		return query.MatchesInstalled(strings.ToLower(name), distro)
	}})
}

// equivalentBuilds scans the builds in dirs of one full name that have an equivalence
// key. Builds stand in for each other only under one name.
func equivalentBuilds(args []string, equivalence string, dirs []string) (store.Report, error) {
	if len(args) != 1 {
		return store.Report{}, errors.New("--equiv needs one full name, such as star/2.7.11b")
	}
	query, err := store.ParseIdentityQuery(equivalence)
	if err != nil {
		return store.Report{}, err
	}
	builds := store.Scan(store.ScanOptions{Dirs: dirs, Name: args[0]})
	if len(builds.Candidates) == 0 {
		return store.Report{}, inLayer(dirs, fmt.Errorf("no build is named %s: --equiv needs a full name, such as star/2.7.11b", args[0]))
	}
	found, err := store.EquivalentIn(args[0], query, builds)
	if err != nil {
		return store.Report{}, inLayer(dirs, fmt.Errorf("no build of %s has the equivalence key %s", args[0], equivalence))
	}
	return found, nil
}

// resolvedNames maps each installed name to the path it resolves to. A directory
// that cannot be read is left out, since the store scan reports it.
func resolvedNames() map[string]string {
	overlays, _ := image.ScanOverlays(image.ScanOptions{})
	return image.FirstPaths(overlays)
}

// printStoreReport lists builds grouped by images directory, as `list` does,
// under one header line each. A row is the address, its mark, the start of the equivalence key and when it was made.
//   - names is the path each installed name resolves to, which decides the mark.
func printStoreReport(scanned store.Report, names map[string]string) {
	width := len(storeListHeader)
	for _, candidate := range scanned.Candidates {
		width = max(width, len(storeAddress(candidate)+storeMark(candidate, names[candidate.Name])))
	}
	root := ""
	for i, candidate := range scanned.Candidates {
		if candidate.Root != root {
			if i > 0 {
				fmt.Println()
			}
			root = candidate.Root
			fmt.Println(dirHeader(root))
			fmt.Printf("%-*s  %-*s  %s\n", width, storeListHeader, equivShownChars, "EQUIV", "CREATED")
		}
		fmt.Println(storeRow(candidate, storeMark(candidate, names[candidate.Name]), width))
	}
	for _, issue := range scanned.Issues {
		utils.PrintWarning("%s cannot be verified: %s", issue.Path, issue.Error)
	}
}

// storeListHeader names the column of the addresses.
const storeListHeader = "BUILD"

// storeRow is one line of the listing, with the equivalence key after width
// columns and then the time of the build, when it is recorded. All but the name
// and the mark are grey, so those two stand out.
func storeRow(candidate store.Candidate, mark string, width int) string {
	pad := strings.Repeat(" ", width-len(storeAddress(candidate)+mark))
	equiv := candidate.Equiv.SHA256
	tail := equiv[:min(len(equiv), equivShownChars)]
	if !candidate.Created.IsZero() {
		tail += "  " + candidate.Created.Local().Format("2006-01-02 15:04")
	}
	return candidate.Name + utils.StyleDim("@"+shortDigest(candidate.Identity)) + mark + pad + "  " + utils.StyleDim(tail)
}

// sortStoreList orders a scan as `list` does: directories nearest first, as they
// were scanned. In a directory it goes by name, the plain-name build of a name
// before its store entries, which go newest first.
func sortStoreList(candidates []store.Candidate) {
	rank := map[string]int{}
	for _, candidate := range candidates {
		if _, seen := rank[candidate.Root]; !seen {
			rank[candidate.Root] = len(rank)
		}
	}
	slices.SortStableFunc(candidates, func(a, b store.Candidate) int {
		return cmp.Or(
			cmp.Compare(rank[a.Root], rank[b.Root]),
			cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.Layout, b.Layout),
			b.Created.Compare(a.Created),
			cmp.Compare(a.Path, b.Path),
		)
	})
}

// storeMark is what follows an address: "  (store)" for a store entry,
// "  (shadowed)" for a plain-name build its name does not resolve to, and nothing
// for one it does.
func storeMark(candidate store.Candidate, resolved string) string {
	switch {
	case candidate.Layout == store.LayoutStored:
		return "  (store)"
	case candidate.Path != resolved:
		return "  (shadowed)"
	}
	return ""
}

// storeAddress renders the address that selects one artifact, which is the form
// every store command accepts back.
func storeAddress(candidate store.Candidate) string {
	return candidate.Name + "@" + shortDigest(candidate.Identity)
}

// shortDigest renders the identity prefix that names the file on disk.
func shortDigest(ref meta.KeyRef) string {
	if len(ref.SHA256) < store.DefaultPrefixChars {
		return ref.SHA256
	}
	return ref.SHA256[:store.DefaultPrefixChars]
}

// storeListDoc is the overlays document of a scan, one record per entry. An
// entry that could not be trusted is a problem.
func storeListDoc(scanned store.Report) *report.Overlays[report.Stored] {
	doc := &report.Overlays[report.Stored]{Overlays: report.List[report.Stored]{}}
	records := artifactcache.Default().NewBatch()
	defer records.Flush()
	read := func(path string) (meta.Runtime, error) { return meta.ReadRuntimeWithCache(path, records) }
	for _, candidate := range scanned.Candidates {
		doc.Overlays = append(doc.Overlays, storedRecordWith(candidate, read))
	}
	for _, issue := range scanned.Issues {
		doc.Problems = append(doc.Problems, report.Problem{Name: issue.Path, Message: issue.Error})
	}
	return doc
}
