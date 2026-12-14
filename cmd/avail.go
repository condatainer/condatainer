package cmd

import (
	"fmt"
	"runtime"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var (
	availExpand      bool
	availDescription bool
	availSources     []string
	availJSON        bool
)

var availCmd = &cobra.Command{
	Use:     "avail [flags] [terms...]",
	Aliases: []string{"av"},
	Short:   "List available recipes",
	Long: `List available recipes (local and remote).

- When duplicates exist, local recipes take precedence.
- needs CNT 1.2.0: the recipe needs CondaTainer 1.2.0 or newer.
- Install one with ` + "`condatainer install <name>`" + `.

` + searchSyntaxHint,
	Example: `  condatainer avail                    # List all
  condatainer avail cellranger         # Substring match
  condatainer avail cellranger 9       # AND search (multiple terms)
  condatainer avail 'cell*'            # Wildcard
  condatainer avail --source lab
  condatainer install cellranger/9.0.1 # Install one of the results`,
	SilenceUsage: true, // Runtime errors should not show usage
	PreRunE: func(cmd *cobra.Command, args []string) error {
		return config.SelectSources(availSources)
	},
	RunE: runAvail,
}

func init() {
	rootCmd.AddCommand(availCmd)
	availCmd.Flags().BoolVarP(&availExpand, "expand", "e", false, "Expand recipe templates into individual variants")
	availCmd.Flags().BoolVar(&availDescription, "desc", false,
		"Show and search descriptions (default: on, off with --expand)")
	availCmd.Flags().StringArrayVarP(&availSources, "source", "s", nil,
		"Use only this configured source, in flag order (repeatable)")
	availCmd.RegisterFlagCompletionFunc("source", sourceHandleCompletion) //nolint:errcheck
	jsonFlag(availCmd.Flags(), &availJSON)
}

// PackageInfo holds information about a build script
type PackageInfo struct {
	Name           string              // name/version format
	Path           string              // full path to build script
	IsContainer    bool                // true if .def file
	IsInstalled    bool                // true if overlay exists
	Source         string              // the handle of the source it came from
	IsTemplate     bool                // true if the recipe has #PH: placeholders
	Description    string              // description string
	TargetTemplate string              // raw #TARGET: pattern (e.g. "grch38/star/{{star_version}}/gencode{{gencode_version}}-{{read_length}}")
	PH             map[string][]string // placeholder values (all values for templates; single-element for expanded)
	PHNames        []string            // placeholders in target order
	NeedsArch      string              // the architectures it builds on, when this machine is not one
	Needs          string              // the release it needs, when this client is too old for it
	Entry          *recipe.Entry       // the index entry it was made from
}

func runAvail(cmd *cobra.Command, args []string) error {
	// Normalize search terms
	filters := normalizeFilters(args)

	// Get installed overlays for marking
	installedOverlays := getInstalledOverlays()

	// Sources are already in precedence order; List merges them first-wins.
	ctx := cmd.Context()
	cat, err := config.OpenCatalog(ctx)
	if err != nil {
		return err
	}
	listed := cat.List(ctx)
	// A missing source changes what the listing means, so say so rather than
	// presenting a short list as if it were complete.
	config.WarnUnreachableSources(ctx, cat)

	entryToPackageInfo := func(name string, e *recipe.Entry) PackageInfo {
		var phNames []string
		if e.IsTemplate {
			phNames = recipe.NewTemplate(e.TargetTemplate).Names()
		}
		var needsArch string
		if e.BuildableOn(runtime.GOARCH) != nil {
			names := make([]string, len(e.Arch))
			for i, a := range e.Arch {
				names[i] = string(a)
			}
			needsArch = strings.Join(names, " or ")
		}
		var source string
		if l, ok := listed[e.Name]; ok {
			source = l.Source.Name
		}
		return PackageInfo{
			NeedsArch:      needsArch,
			Needs:          listed[name].Needs,
			Name:           name,
			Path:           e.Path,
			IsContainer:    strings.HasSuffix(e.Path, ".def"),
			IsInstalled:    installedOverlays[name],
			Source:         source,
			IsTemplate:     e.IsTemplate,
			Description:    e.Description,
			TargetTemplate: e.TargetTemplate,
			PH:             e.PH,
			PHNames:        phNames,
			Entry:          e,
		}
	}

	distro := projectDefaultDistro()
	distroLower := strings.ToLower(distro)
	aliasOf := func(name string) string {
		lower := strings.ToLower(name)
		if alias := module.ShortForm(distroLower, lower); alias != lower {
			return alias
		}
		return ""
	}

	// Build search query (exact-first: check if the first term names a known script).
	// Templates are unexpanded here, so a concrete variant name misses the map — fall
	// back to Lookup, which matches #TARGET: patterns without expanding.
	var availExactLookup func(string) bool
	if len(filters) > 1 {
		availExactLookup = func(term string) bool {
			for name := range listed {
				lower := strings.ToLower(name)
				if lower == term || aliasOf(name) == term {
					return true
				}
			}
			_, found, err := cat.Lookup(ctx, term)
			return err == nil && found
		}
	}
	query := NewSearchQuery(filters, availExactLookup)

	// Descriptions are shown by default, but not under --expand where they would repeat
	// on every variant. An explicit --desc=false overrides either default.
	showDescription := !availExpand
	if cmd.Flags().Changed("desc") {
		showDescription = availDescription
	}

	// Match names always, descriptions only while they are shown, so every hit is
	// visible in the output. Placeholder keys and values are never matched.
	matches := func(name string) bool {
		return query.MatchesOrAlias(name, aliasOf(name))
	}
	matchesEntry := func(name, description string) bool {
		if !showDescription {
			return matches(name)
		}
		return query.MatchesOrAliasWithText(name, aliasOf(name), description)
	}

	// Collect matches. Without --expand only templates and plain entries are considered,
	// so templates stay collapsed to a group header and nothing is expanded.
	filtered := make([]PackageInfo, 0)
	seen := make(map[string]bool)
	// Plain entries and template headers.
	for name, l := range listed {
		seen[name] = true
		if matchesEntry(name, l.Entry.Description) {
			filtered = append(filtered, entryToPackageInfo(name, l.Entry))
		}
	}

	// --expand: list variants individually. A matching template contributes all of
	// its variants; otherwise each variant must match on its own.
	if availExpand {
		for _, l := range listed {
			e := l.Entry
			if !e.IsTemplate || l.Needs != "" {
				continue
			}
			templateMatched := matchesEntry(e.Name, e.Description)
			for _, variant := range recipe.NewTemplate(e.TargetTemplate).Enumerate(e.PH) {
				if seen[variant.Name] {
					continue
				}
				seen[variant.Name] = true
				description := interpolate(e.Description, variant.Vars)
				if templateMatched || matchesEntry(variant.Name, description) {
					pi := entryToPackageInfo(variant.Name, e)
					pi.Description = description
					pi.IsTemplate = false
					pi.PH = singleValues(variant.Vars)
					filtered = append(filtered, pi)
				}
			}
		}
	}

	// Sort by name
	sort.Slice(filtered, func(i, j int) bool {
		return filtered[i].Name < filtered[j].Name
	})

	if availJSON {
		return report.Write(cmd.OutOrStdout(), availDoc(filtered, aliasOf, skippedRecipes(cat)))
	}

	if len(filtered) == 0 {
		utils.PrintWarning("No matching build scripts found.")
		// A term occurring only inside a variant name (e.g. "gencode47-101") cannot
		// match without --expand, so point at -e instead of leaving a bare miss.
		hasTemplates := false
		for _, l := range listed {
			if l.Entry.IsTemplate && l.Needs == "" {
				hasTemplates = true
				break
			}
		}
		if !availExpand && len(filters) > 0 && hasTemplates {
			utils.PrintNote("Templates are listed collapsed — use `-e` to search individual variants.")
		}
		return nil
	}

	// --expand prints variants in place of the template headers they came from. A
	// template for a newer client has no variants to list, so its header stays.
	for _, pkg := range filtered {
		switch {
		case !pkg.IsTemplate:
			fmt.Println(formatPackageLine(pkg, distro, showDescription))
		case !availExpand || pkg.Needs != "":
			fmt.Println(formatTemplateLine(pkg, showDescription))
		}
	}

	// Summarize per source when more than one contributed.
	if len(cat) > 1 {
		counts := map[string]int{}
		for _, pkg := range filtered {
			counts[pkg.Source]++
		}
		if len(counts) > 1 {
			parts := make([]string, 0, len(counts))
			for _, src := range cat {
				if n := counts[src.Name]; n > 0 {
					parts = append(parts, fmt.Sprintf("%d from %s", n, src.Name))
				}
			}
			fmt.Println()
			utils.PrintMessage("Found %s.", strings.Join(parts, ", "))
		}
	}

	return nil
}

// availDoc is the recipes document for the listed recipes. With --expand it
// holds the variants and not the templates they came from. Each recipe that cannot be read is a problem.
func availDoc(listed []PackageInfo, aliasOf func(string) string, skipped []catalog.SkippedRecipe) *report.Recipes {
	doc := &report.Recipes{Recipes: report.List[report.Recipe]{}}
	for _, s := range skipped {
		doc.Problems = append(doc.Problems, report.Problem{Name: s.Key, Message: s.Err.Error()})
	}
	for _, pkg := range listed {
		if availExpand && pkg.IsTemplate && pkg.Needs == "" {
			continue
		}
		e := pkg.Entry
		rec := report.Recipe{
			Overlay:     report.Overlay{Name: pkg.Name, Type: e.Type},
			Alias:       aliasOf(pkg.Name),
			Installed:   pkg.IsInstalled,
			Buildable:   pkg.NeedsArch == "" && pkg.Needs == "",
			Needs:       pkg.Needs,
			Source:      pkg.Source,
			Recipe:      pkg.Path,
			Description: pkg.Description,
			URL:         e.URL,
			Deps:        e.Deps,
		}
		for _, arch := range e.Arch {
			rec.BuildsOn = append(rec.BuildsOn, string(arch))
		}
		switch {
		case pkg.IsTemplate:
			rec.Template = &report.Template{Target: pkg.TargetTemplate, Order: pkg.PHNames, Values: pkg.PH}
		case pkg.TargetTemplate != "":
			// A variant: each placeholder has the one value it was expanded with.
			vars := make(map[string]string, len(pkg.PH))
			for name, values := range pkg.PH {
				if len(values) == 1 {
					vars[name] = values[0]
				}
			}
			rec.Template = &report.Template{Target: pkg.TargetTemplate, Placeholders: vars}
			rec.Deps = make([]string, len(e.Deps))
			for i, dep := range e.Deps {
				rec.Deps[i] = interpolate(dep, vars)
			}
		}
		doc.Recipes = append(doc.Recipes, rec)
	}
	return doc
}

// interpolate substitutes {{key}} tokens, used to render a variant's description.
func interpolate(text string, vars map[string]string) string {
	for k, v := range vars {
		text = strings.ReplaceAll(text, "{{"+k+"}}", v)
	}
	return text
}

// singleValues records the one value chosen per placeholder for a variant.
func singleValues(vars map[string]string) map[string][]string {
	out := make(map[string][]string, len(vars))
	for k, v := range vars {
		out[k] = []string{v}
	}
	return out
}

// getInstalledOverlays returns a set of installed overlay names from all search paths
func getInstalledOverlays() map[string]bool {
	scan, err := image.ScanOverlays(image.ScanOptions{})
	if err != nil {
		utils.PrintWarning("%v", err)
	}
	return image.Names(scan)
}

// maxInlinePLValues is the largest number of concrete placeholder values listed
// inline. Longer lists collapse to a "first-last  (n values)" range summary;
// users can <Tab>-complete the individual values when prompted.
const maxInlinePLValues = 5

// formatTemplateLine formats a template (PH) package as a collapsed group header,
// with each placeholder's values and a variant count:
//
//	grch38/star-gencode  [10 variants]
//	    gencode_version: 22-49  (28 values)
//	    read_length:     151, 101, *
func formatTemplateLine(pkg PackageInfo, showDescription bool) string {
	// Compute variant count as the Cartesian product of concrete (non-*) values.
	variantCount := 1
	for _, vals := range pkg.PH {
		concrete := 0
		for _, v := range vals {
			if v != "*" {
				concrete++
			}
		}
		if concrete > 0 {
			variantCount *= concrete
		}
	}
	if variantCount == 1 && len(pkg.PH) == 0 {
		variantCount = 0
	}

	var labelParts []string
	if variantCount > 0 {
		labelParts = append(labelParts, utils.StyleDim(fmt.Sprintf("%d variants", variantCount)))
	} else {
		labelParts = append(labelParts, utils.StyleDim("template"))
	}
	for _, need := range needLabels(pkg) {
		labelParts = append(labelParts, utils.StyleWarning(need))
	}
	if pkg.Source != "" {
		labelParts = append(labelParts, pkg.Source)
	}

	line := fmt.Sprintf("%s  %s%s%s", utils.StyleName(pkg.Name),
		utils.StyleDim("["), strings.Join(labelParts, utils.StyleDim(", ")), utils.StyleDim("]"))
	if showDescription && pkg.Description != "" {
		line += "\n" + formatDescription(pkg.Description, 2, terminalWidth())
	}
	if pkg.TargetTemplate != "" {
		line += "\n  → " + pkg.TargetTemplate
	}

	// Show placeholder value summaries with aligned keys.
	// First pass: compute max key length for alignment.
	maxKeyLen := 0
	for _, key := range pkg.PHNames {
		if _, ok := pkg.PH[key]; ok && len(key) > maxKeyLen {
			maxKeyLen = len(key)
		}
	}
	for _, key := range pkg.PHNames {
		vals, ok := pkg.PH[key]
		if !ok {
			continue
		}
		var concrete []string
		hasOpen := false
		for _, v := range vals {
			if v == "*" {
				hasOpen = true
			} else {
				concrete = append(concrete, v)
			}
		}
		n := len(concrete)
		var display string
		if n > maxInlinePLValues {
			display = fmt.Sprintf("%s-%s  %s", concrete[n-1], concrete[0], utils.StyleDim(fmt.Sprintf("(%d values)", n)))
		} else {
			display = strings.Join(concrete, ", ")
		}
		if hasOpen {
			display += ", *"
		}
		// Pad key to align values column
		padding := strings.Repeat(" ", maxKeyLen-len(key))
		line += fmt.Sprintf("\n  - %s:%s  %s", key, padding, display)
	}

	return line
}

// formatPackageLine formats a package for display. Descriptions use their own
// indented line, matching template entries and keeping metadata/aliases compact.
func formatPackageLine(pkg PackageInfo, distro string, showDescription bool) string {
	line := utils.StyleName(pkg.Name)

	// Compute alias before highlighting (e.g. "ubuntu24/build-essential" → "[build-essential]")
	var alias string
	if distro != "" {
		if a := module.ShortForm(distro, pkg.Name); a != pkg.Name {
			alias = a
		}
	}

	// Build suffix
	var suffixes []string
	if pkg.IsInstalled {
		suffixes = append(suffixes, utils.StyleSuccess("installed"))
	}
	if pkg.IsContainer {
		suffixes = append(suffixes, "container")
	}
	for _, need := range needLabels(pkg) {
		suffixes = append(suffixes, utils.StyleWarning(need))
	}
	if pkg.Source != "" {
		suffixes = append(suffixes, pkg.Source)
	}

	if len(suffixes) > 0 {
		line = fmt.Sprintf("%s (%s)", line, strings.Join(suffixes, ", "))
	}

	if alias != "" {
		line += "  " + ("[" + alias + "]")
	}

	if showDescription && pkg.Description != "" {
		line += "\n" + formatDescription(pkg.Description, 2, terminalWidth())
	}

	return line
}

// needLabels says what a recipe needs that this client or machine does not have.
func needLabels(pkg PackageInfo) []string {
	var out []string
	if pkg.Needs != "" {
		out = append(out, "needs CNT "+pkg.Needs)
	}
	if pkg.NeedsArch != "" {
		out = append(out, "needs "+pkg.NeedsArch)
	}
	return out
}

// skippedRecipes are the recipes the catalog's sources could not read, in search order.
func skippedRecipes(cat catalog.Catalog) []catalog.SkippedRecipe {
	var out []catalog.SkippedRecipe
	for _, src := range cat {
		for _, s := range src.Skipped {
			if s.Newer == nil {
				out = append(out, s)
			}
		}
	}
	return out
}
