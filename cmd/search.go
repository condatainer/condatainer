package cmd

import (
	"context"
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
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/choice"
	"github.com/spf13/cobra"
)

var (
	searchConda    bool
	searchChannels []string
	searchLimit    int
	searchDesc     bool
	searchSources  []string
	searchTypes    []artifact.Type
	searchJSON     bool
)

var searchCmd = &cobra.Command{
	Use:     "search [flags] [terms...]",
	Aliases: []string{"avail", "av"},
	Short:   "Search recipes and Conda packages",
	Long: `List the recipes and the Conda package that overlays can be created from.

Recipes:
- A template also matches by the names it can build.
- Only the values that match are shown. A long list is shortened.
- --desc searches the descriptions too, not only the names.
- With the same name in two sources, only the first source's is listed.

Conda packages:
- One plain name also finds the package of exactly that name, an app.
- It is not listed when a recipe has that name, since create uses the recipe.
- --conda takes one name, and lists the packages with a similar name.

` + searchSyntaxHint,
	Example: `  condatainer search                    # List all recipes
  condatainer search cellranger         # Substring match
  condatainer search cellranger 9       # Only the versions with a 9
  condatainer search 'cell*'            # Wildcard
  condatainer search --desc single-cell # Search the descriptions too
  condatainer search --type app,os
  condatainer search --conda samtool    # Similar Conda packages`,
	SilenceUsage: true, // Runtime errors should not show usage
	PreRunE: func(cmd *cobra.Command, args []string) error {
		return config.SelectSources(searchSources)
	},
	RunE: runSearch,
}

func init() {
	rootCmd.AddCommand(searchCmd)
	f := searchCmd.Flags()
	f.BoolVar(&searchConda, "conda", false, "List Conda packages with a similar name")
	f.StringArrayVarP(&searchChannels, "channel", "c", nil, "With --conda, search this channel instead (repeatable)")
	f.IntVarP(&searchLimit, "limit", "l", 100, "With --conda, results to ask for (max 1000)")
	f.BoolVar(&searchDesc, "desc", false, "Search the descriptions too")
	choiceListFlag(searchCmd, &searchTypes, "type", "t", choice.Of(artifact.TypeOS, artifact.TypeApp, artifact.TypeData), "Only these types, comma separated")
	f.StringArrayVarP(&searchSources, "source", "s", nil,
		"Use only this configured source, in flag order (repeatable)")
	searchCmd.RegisterFlagCompletionFunc("source", sourceHandleCompletion) //nolint:errcheck
	jsonFlag(f, &searchJSON)
}

var (
	errNoRecipes       = errors.New("no recipes available")
	errNoRecipesMatch  = errors.New("no recipes match")
	errNoCondaPackages = errors.New("no packages found")
	errNeedsConda      = errors.New("needs --conda")
	errRecipesOnly     = errors.New("is for recipes, not for --conda")
	errOneCondaName    = errors.New("--conda takes one package name")
	errSearchLimit     = fmt.Errorf("--limit must be from 1 to %d", conda.MaxSearchLimit)
)

func runSearch(cmd *cobra.Command, args []string) error {
	of, err := []string{"channel", "limit"}, errNeedsConda
	if searchConda {
		of, err = []string{"desc", "type", "source"}, errRecipesOnly
	}
	for _, name := range of {
		if cmd.Flags().Changed(name) {
			return fmt.Errorf("--%s %w", name, err)
		}
	}
	if !searchConda {
		return searchRecipes(cmd, args)
	}
	if len(args) != 1 {
		return errOneCondaName
	}
	if searchLimit < 1 || searchLimit > conda.MaxSearchLimit {
		return errSearchLimit
	}
	return searchCondaPackages(cmd, args[0])
}

// searchCondaPackages lists the Conda packages with a name like query, the one of that very name first.
func searchCondaPackages(cmd *cobra.Command, query string) error {
	channels := conda.Channels()
	if len(searchChannels) > 0 {
		channels = searchChannels
	}
	// The similar names are cut at the limit, which may leave out the name itself.
	exact, _, err := conda.SearchCondaPackages(cmd.Context(), query, channels, false, 0)
	if err != nil {
		return err
	}
	similar, capped, err := conda.SearchCondaPackages(cmd.Context(), query, channels, true, searchLimit)
	if err != nil {
		return err
	}
	results := withExactFirst(exact, similar)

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

	for _, r := range results {
		fmt.Println(formatCondaPackage(r))
	}
	if capped {
		utils.PrintWarning("%s", incomplete)
	}
	if len(results) == 0 {
		return fmt.Errorf("%w for %q in channels: %s", errNoCondaPackages, query, strings.Join(channels, ", "))
	}
	return nil
}

// withExactFirst puts the package of the very name before the similar ones, once. One with no version for this machine is left out.
func withExactFirst(exact, similar []conda.CondaSearchResult) []conda.CondaSearchResult {
	var out []conda.CondaSearchResult
	for _, r := range slices.Concat(exact, similar) {
		if len(r.Versions) > 0 && !slices.ContainsFunc(out, func(o conda.CondaSearchResult) bool { return o.Name == r.Name && o.Channel == r.Channel }) {
			out = append(out, r)
		}
	}
	return out
}

// formatCondaPackage formats a package as the recipe list does: the name, its description, and a long version list shortened.
func formatCondaPackage(r conda.CondaSearchResult) string {
	out := fmt.Sprintf("%s (%s)", utils.StyleName(r.Name), r.Channel)
	if r.Summary != "" {
		out += "\n" + formatDescription(r.Summary, 2, terminalWidth())
	}
	switch n := len(r.Versions); {
	case n > maxInlinePLValues:
		out += fmt.Sprintf("\n  - version:  %s  %s", shortList(r.Versions), utils.StyleDim(fmt.Sprintf("(%d values)", n)))
	case n > 0:
		out += "\n  - version:  " + strings.Join(r.Versions, ", ")
	}
	return out
}

// shortList is the two ends of a list.
func shortList(values []string) string {
	return values[0] + ", ..., " + values[len(values)-1]
}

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

// searchRecipes lists the recipes that match every term, or all of them.
func searchRecipes(cmd *cobra.Command, args []string) error {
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
	if len(searchTypes) > 0 {
		maps.DeleteFunc(listed, func(_ string, l catalog.Listing) bool {
			return !slices.Contains(searchTypes, l.Entry.Type)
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
	var exactLookup func(string) bool
	if len(filters) > 1 {
		exactLookup = func(term string) bool {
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
	query := NewSearchQuery(filters, exactLookup)

	matchesEntry := func(name, description string) bool {
		if !searchDesc {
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

	if searchJSON {
		return report.Write(cmd.OutOrStdout(), recipesDoc(filtered, aliasOf, cat))
	}

	var pkg *conda.CondaSearchResult
	if oneCondaName(cmd, args) {
		pkg = unshadowedPackage(ctx, cat, distro, args[0])
	}
	if len(filtered) == 0 && pkg == nil {
		if len(filters) == 0 && len(searchTypes) == 0 {
			return errNoRecipes
		}
		if oneCondaName(cmd, args) {
			return fmt.Errorf("%w; `condatainer search --conda %s` lists Conda packages with a similar name", errNoRecipesMatch, args[0])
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
	if pkg != nil {
		fmt.Println(formatCondaPackage(*pkg))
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

// oneCondaName reports whether the search was for one plain name that can be a Conda package. A package becomes an app and comes from no recipe source.
func oneCondaName(cmd *cobra.Command, args []string) bool {
	if len(args) != 1 || strings.Contains(args[0], "/") || module.CheckName(args[0], false) != nil {
		return false
	}
	if len(searchTypes) > 0 && !slices.Contains(searchTypes, artifact.TypeApp) {
		return false
	}
	return !cmd.Flags().Changed("source")
}

// condaPackage finds the package of exactly that name in the configured channels, or nothing. Tests replace it.
var condaPackage = func(ctx context.Context, name string) ([]conda.CondaSearchResult, error) {
	results, _, err := conda.SearchCondaPackages(ctx, name, conda.Channels(), false, 0)
	return results, err
}

// unshadowedPackage is the Conda package of that name, or nil when there is none for this machine or a recipe has the name, which an install takes first. A failed request is a warning.
func unshadowedPackage(ctx context.Context, cat catalog.Catalog, distro, name string) *conda.CondaSearchResult {
	if named, err := recipesNamed(ctx, cat, distro, module.Normalize(name)); err != nil || len(named) > 0 {
		return nil
	}
	results, err := condaPackage(ctx, name)
	if err != nil {
		utils.PrintWarning("Conda packages are not searched: %v", err)
		return nil
	}
	if len(results) == 0 || len(results[0].Versions) == 0 {
		return nil
	}
	return &results[0]
}

// recipesDoc is the recipes document for the listed recipes. Each source and each recipe that cannot be read is a problem.
func recipesDoc(listed []PackageInfo, aliasOf func(string) string, cat catalog.Catalog) *report.Recipes {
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
//	    gencode_version: 49..22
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
//   - In any other list, whole numbers in a row are a range. One still long is its two ends and how many it holds.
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
	case n > 0:
		folded := notation.FoldRanges(shown)
		if len(folded) > maxInlinePLValues {
			count = fmt.Sprintf("(%d values)", n)
			folded = []string{shortList(shown)}
		}
		shown = folded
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
