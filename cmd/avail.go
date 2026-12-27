package cmd

import (
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/choice"
	"github.com/spf13/cobra"
)

var (
	availDescription bool
	availSources     []string
	availTypes       []artifact.Type
	availJSON        bool
)

var availCmd = &cobra.Command{
	Use:     "avail [flags] [terms...]",
	Aliases: []string{"av"},
	Short:   "List available recipes",
	Long: `List the recipes that overlays can be created from.

- A recipe in several sources comes from the first one.
- A template also matches by the names it can build.
- A search shows only the values it matches. A long list is shortened.
- A search reads names only. --desc searches the descriptions too.

` + searchSyntaxHint,
	Example: `  condatainer avail                    # List all
  condatainer avail cellranger         # Substring match
  condatainer avail cellranger 9       # Only the versions with a 9
  condatainer avail 'cell*'            # Wildcard
  condatainer avail --desc single-cell # Search the descriptions too
  condatainer avail --type app,os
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
	availCmd.Flags().BoolVar(&availDescription, "desc", false, "Search the descriptions too")
	choiceListFlag(availCmd, &availTypes, "type", "t", choice.Of(artifact.TypeOS, artifact.TypeApp, artifact.TypeData), "Only these types, comma separated")
	availCmd.Flags().StringArrayVarP(&availSources, "source", "s", nil,
		"Use only this configured source, in flag order (repeatable)")
	availCmd.RegisterFlagCompletionFunc("source", sourceHandleCompletion) //nolint:errcheck
	jsonFlag(availCmd.Flags(), &availJSON)
}

var (
	errNoRecipes      = errors.New("no recipes available")
	errNoRecipesMatch = errors.New("no recipes match")
)

// PackageInfo holds information about a recipe
type PackageInfo struct {
	Name           string              // name/version format
	Path           string              // full path to the recipe
	Type           artifact.Type       // what it builds
	IsInstalled    bool                // true if overlay exists
	Source         string              // the handle of the source it came from
	IsTemplate     bool                // true if the recipe has #PH: placeholders
	Description    string              // description string
	TargetTemplate string              // raw #TARGET: pattern (e.g. "grch38/star/{{star_version}}/gencode{{gencode_version}}-{{read_length}}")
	PH             map[string][]string // the values of each placeholder
	PHNames        []string            // placeholders in target order
	Matched        map[string]bool     // "name=value" of each value a search matches; nil shows every value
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
	if len(availTypes) > 0 {
		maps.DeleteFunc(listed, func(_ string, l catalog.Listing) bool {
			return !slices.Contains(availTypes, l.Entry.Type)
		})
	}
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
			Type:           e.Type,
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

	// Build search query (full names when a term names a known recipe).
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

	matchesEntry := func(name, description string) bool {
		if !availDescription {
			description = ""
		}
		return query.MatchesOrAliasWithText(name, aliasOf(name), description)
	}

	// A full name with a value of the user's own, where the template takes any.
	var typed *catalog.Match
	if len(args) == 1 && module.CheckName(module.Normalize(args[0]), false) == nil {
		if m, found, err := cat.Lookup(ctx, args[0]); err == nil && found && len(m.Vars) > 0 {
			typed = m
		}
	}
	// variantsOf lists the variants of a template: one per combination of its listed values, and the typed name.
	variantsOf := func(e *recipe.Entry) []recipe.Variant {
		out := recipe.NewTemplate(e.TargetTemplate).Enumerate(e.PH)
		if typed != nil && typed.Entry == e {
			out = append(out, recipe.Variant{Name: module.Normalize(args[0]), Vars: typed.Vars})
		}
		return out
	}
	// matchedValues is the "name=value" of each value in a variant that matches, or nil when none does.
	matchedValues := func(e *recipe.Entry) map[string]bool {
		var out map[string]bool
		for _, v := range variantsOf(e) {
			if !matchesEntry(v.Name, interpolate(e.Description, v.Vars)) {
				continue
			}
			if out == nil {
				out = map[string]bool{}
			}
			for name, value := range v.Vars {
				out[name+"="+value] = true
			}
		}
		return out
	}

	// A template is one line, listed when it or one of its variants matches. One for a newer client has no variants to read.
	filtered := make([]PackageInfo, 0)
	for name, l := range listed {
		var matched map[string]bool
		if l.Entry.IsTemplate && l.Needs == "" && len(filters) > 0 {
			matched = matchedValues(l.Entry)
		}
		if matched == nil && !matchesEntry(name, l.Entry.Description) {
			continue
		}
		pkg := entryToPackageInfo(name, l.Entry)
		pkg.Matched = matched
		filtered = append(filtered, pkg)
	}

	// Sort by name
	sort.Slice(filtered, func(i, j int) bool {
		return filtered[i].Name < filtered[j].Name
	})

	if availJSON {
		return report.Write(cmd.OutOrStdout(), availDoc(filtered, aliasOf, cat))
	}

	if len(filtered) == 0 {
		if len(filters) == 0 && len(availTypes) == 0 {
			return errNoRecipes
		}
		return errNoRecipesMatch
	}

	for _, pkg := range filtered {
		if pkg.IsTemplate {
			fmt.Println(formatTemplateLine(pkg))
		} else {
			fmt.Println(formatPackageLine(pkg, distro))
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

// availDoc is the recipes document for the listed recipes. Each source and each recipe that cannot be read is a problem.
func availDoc(listed []PackageInfo, aliasOf func(string) string, cat catalog.Catalog) *report.Recipes {
	doc := &report.Recipes{Recipes: report.List[report.Recipe]{}}
	for _, src := range cat {
		if src.Err != nil {
			doc.Problems = append(doc.Problems, report.Problem{Name: src.Name, Message: fmt.Sprintf("source cannot be read: %v", src.Err)})
		}
	}
	for _, s := range skippedRecipes(cat) {
		doc.Problems = append(doc.Problems, report.Problem{Name: s.Key, Message: s.Err.Error()})
	}
	for _, pkg := range listed {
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
		if pkg.IsTemplate {
			rec.Template = &report.Template{Target: pkg.TargetTemplate, Order: pkg.PHNames, Values: pkg.PH}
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

// getInstalledOverlays returns a set of installed overlay names from all search paths
func getInstalledOverlays() map[string]bool {
	scan, err := image.ScanOverlays(image.ScanOptions{})
	if err != nil {
		utils.PrintWarning("%v", err)
	}
	return image.Names(scan)
}

// maxInlinePLValues is the largest number of concrete placeholder values listed
// inline when a search does not narrow them. Longer lists collapse to "first, ..., last  (n values)".
const maxInlinePLValues = 5

// formatTemplateLine formats a template (PH) package as a collapsed group header,
// with each placeholder's values and a variant count:
//
//	grch38/star-gencode  [data, 10 variants]
//	    gencode_version: 49, ..., 22  (28 values)
//	    read_length:     151, 101, *
func formatTemplateLine(pkg PackageInfo) string {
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
	if pkg.Type != "" {
		labelParts = append(labelParts, string(pkg.Type))
	}
	if variantCount > 0 {
		labelParts = append(labelParts, utils.StyleDim(fmt.Sprintf("%d %s", variantCount, plural("variant", variantCount))))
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
	if pkg.Description != "" {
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
		// Pad the key to align the values column.
		label := fmt.Sprintf("  - %s:%s  ", key, strings.Repeat(" ", maxKeyLen-len(key)))
		line += "\n" + label + formatTemplateValues(pkg, key, vals, len(label))
	}

	return line
}

// formatTemplateValues writes the values of one placeholder, from column indent on.
//   - A list a search narrows is the values it matches, and how many of the list those are.
//   - Any other long list is its two ends and how many it holds.
//   - The values are wrapped to the terminal.
//   - A `*` always stays, since the template takes any value.
func formatTemplateValues(pkg PackageInfo, key string, vals []string, indent int) string {
	var shown []string
	total, open := 0, false
	for _, v := range vals {
		if v == "*" {
			open = true
			continue
		}
		total++
		if pkg.Matched == nil || pkg.Matched[key+"="+v] {
			shown = append(shown, v)
		}
	}
	count := ""
	switch n := len(shown); {
	case n > 0 && n < total:
		count = fmt.Sprintf("(%d of %d)", n, total)
	case n > maxInlinePLValues:
		count = fmt.Sprintf("(%d values)", n)
		shown = []string{shown[0], "...", shown[n-1]}
	}
	if open {
		shown = append(shown, "*")
	}
	out := strings.TrimLeft(formatDescription(strings.Join(shown, ", "), indent, terminalWidth()), " ")
	if count == "" {
		return out
	}
	// The count goes below the values when it does not fit after them.
	gap := "  "
	last := len(out) - strings.LastIndex(out, "\n") - 1
	if !strings.Contains(out, "\n") {
		last += indent
	}
	if width := terminalWidth(); width > 0 && last+len(gap)+len(count) > width {
		gap = "\n" + strings.Repeat(" ", indent)
	}
	return out + gap + utils.StyleDim(count)
}

// formatPackageLine formats a package for display. Descriptions use their own
// indented line, matching template entries and keeping metadata/aliases compact.
func formatPackageLine(pkg PackageInfo, distro string) string {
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
	if pkg.Type != "" {
		suffixes = append(suffixes, string(pkg.Type))
	}
	if pkg.IsInstalled {
		suffixes = append(suffixes, utils.StyleSuccess("installed"))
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

	if pkg.Description != "" {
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
