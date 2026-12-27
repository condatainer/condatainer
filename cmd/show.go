package cmd

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var showCmd = &cobra.Command{
	Use:   "show [flags] <recipe>",
	Short: "Show the details of a recipe",
	Long: `Show the details of a recipe, installed or not.

- Every version or value it can be built with
- What it depends on, and the resources its build asks for
- The questions its build asks, and the variables the overlay sets

A full name shows that one version.`,
	Example: `  condatainer show cellranger        # Every version
  condatainer show cellranger/9.0.1  # One version`,
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,
	RunE:         runShow,
}

func init() {
	rootCmd.AddCommand(showCmd)
}

var errNoSuchRecipe = errors.New("no recipe is named")

func runShow(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	if utils.IsOverlay(args[0]) || utils.IsSif(args[0]) {
		return fmt.Errorf("%s is an overlay, not a recipe; use `condatainer inspect` for an overlay", args[0])
	}
	cat, err := config.OpenCatalog(ctx)
	if err != nil {
		return err
	}
	config.WarnUnreachableSources(ctx, cat)

	found, err := recipesNamed(ctx, cat, projectDefaultDistro(), args[0])
	if err != nil {
		return err
	}
	if len(found) == 0 {
		return fmt.Errorf("%w %s", errNoSuchRecipe, args[0])
	}
	installed := slices.Sorted(maps.Keys(getInstalledOverlays()))
	for i, r := range found {
		if i > 0 {
			fmt.Println()
		}
		if err := displayRecipe(ctx, cat, r, installed); err != nil {
			return err
		}
	}
	return nil
}

// shownRecipe is one recipe a name stands for. Vars holds the values when the name is one variant of a template.
type shownRecipe struct {
	catalog.Listing
	Vars map[string]string
}

// recipesNamed finds the recipes a name stands for, as written and then under the distro.
//   - A recipe's own name, or a full name it builds, is that one recipe.
//   - Any other name is each recipe that lacks only the version: cellranger is the template that builds cellranger/{{version}}.
func recipesNamed(ctx context.Context, cat catalog.Catalog, distro, raw string) ([]shownRecipe, error) {
	name := strings.TrimSuffix(module.Normalize(raw), "/")
	if name == "" {
		return nil, nil
	}
	names := []string{name}
	if distro != "" {
		names = append(names, distro+"/"+name)
	}
	listed := cat.List(ctx)
	for _, name := range names {
		m, ok, err := cat.Lookup(ctx, name)
		if err != nil {
			return nil, err
		}
		if ok {
			return []shownRecipe{{Listing: catalog.Listing{Entry: m.Entry, Source: m.Source}, Vars: m.Vars}}, nil
		}
		var out []shownRecipe
		for _, key := range slices.Sorted(maps.Keys(listed)) {
			if lacksVersion(listed[key].Entry, name) {
				out = append(out, shownRecipe{Listing: listed[key]})
			}
		}
		if len(out) > 0 {
			return out, nil
		}
	}
	return nil, nil
}

// lacksVersion reports whether what e builds is name/ and a version.
func lacksVersion(e *recipe.Entry, name string) bool {
	if e.IsTemplate {
		_, ok := catalog.VersionAxis(name, e)
		return ok
	}
	rest, ok := strings.CutPrefix(e.Name, name+"/")
	return ok && !strings.Contains(rest, "/")
}

// displayRecipe prints one recipe. One for a newer client is only what the index says, since this client cannot read its file.
func displayRecipe(ctx context.Context, cat catalog.Catalog, r shownRecipe, installed []string) error {
	e := r.Entry
	rec := &recipe.Recipe{Entry: *e}
	if r.Needs == "" {
		text, err := cat.ReadPath(ctx, r.Source, e.Path)
		if err != nil {
			return err
		}
		if rec, err = recipe.Parse(e.Path, strings.NewReader(string(text))); err != nil {
			return err
		}
		if len(r.Vars) > 0 {
			if rec, err = recipe.Expand(rec, r.Vars); err != nil {
				return err
			}
		}
	}
	builds := ""
	if rec.IsTemplate {
		builds = e.TargetTemplate
	} else if e.IsTemplate {
		builds = rec.Name
	}

	fmt.Println(utils.StyleTitle("Recipe"))
	showField("Name:", utils.StyleName(e.Name))
	showField("Builds:", builds)
	showField("Description:", rec.Description)
	showField("Homepage:", rec.URL)
	showField("License:", rec.License)
	showField("Type:", typeLabel(e.Type))
	showField("Source:", r.Source.Name)
	if r.Needs != "" {
		showField("Needs:", utils.StyleWarning("CondaTainer "+r.Needs))
	}
	if err := e.BuildableOn(runtime.GOARCH); err != nil {
		showField("Builds on:", utils.StyleWarning(strings.Join(archNames(e.Arch), " or ")))
	}
	if have := installedVariants(rec, installed); len(have) > 0 {
		showField("Installed:", utils.StyleSuccess(strings.Join(have, ", ")))
	} else {
		showField("Installed:", "no")
	}

	if rec.IsTemplate && r.Needs == "" {
		fmt.Println(utils.StyleTitle("Values"))
		for _, axis := range recipe.NewTemplate(e.TargetTemplate).Names() {
			displayAxis(axis, e.PH[axis], e.PHDefault[axis])
		}
	}
	displayBuildNeeds(rec)

	notes, lines := map[string]string{}, make([]string, 0, len(rec.Env))
	for _, v := range rec.Env {
		lines = append(lines, v.Key+"="+v.Value(nil))
		if v.Note != "" {
			notes[v.Key] = v.Note
		}
	}
	displayEnvVars(notes, lines)
	return nil
}

// showField prints one line of a section, wrapped below its value. An empty value prints nothing.
func showField(label, value string) {
	if value == "" {
		return
	}
	const indent = 17
	fmt.Printf("  %-14s %s\n", label, strings.TrimLeft(formatDescription(value, indent, terminalWidth()), " "))
}

// displayAxis prints every value of one placeholder, in the order of the recipe.
func displayAxis(axis string, values []string, def string) {
	count := len(slices.DeleteFunc(slices.Clone(values), func(v string) bool { return v == "*" }))
	head := fmt.Sprintf("%s (%d)", axis, count)
	if def != "" {
		head += ", default " + def
	}
	fmt.Printf("  %s:\n%s\n", head, formatDescription(strings.Join(values, ", "), 4, terminalWidth()))
}

// displayBuildNeeds prints what a build needs: its dependencies, its resources and its questions.
func displayBuildNeeds(rec *recipe.Recipe) {
	var resources []string
	res := rec.Resources
	if res.Ncpu.Line > 0 {
		resources = append(resources, fmt.Sprintf("%v CPUs", res.Ncpu.Value))
	}
	if res.Mem.Line > 0 {
		resources = append(resources, res.Mem.Value.String()+" memory")
	}
	if res.Time.Line > 0 {
		resources = append(resources, res.Time.Value.String()+" time")
	}
	if res.Gpu.Line > 0 {
		resources = append(resources, "GPU "+res.Gpu.Value.String())
	}
	prompts := rec.Prompts(runtime.GOARCH)
	if len(rec.Deps) == 0 && len(resources) == 0 && len(prompts) == 0 {
		return
	}
	fmt.Println(utils.StyleTitle("Build"))
	showField("Depends on:", strings.Join(rec.Deps, ", "))
	showField("Resources:", strings.Join(resources, ", "))
	for _, prompt := range prompts {
		showField("Asks for:", strings.ReplaceAll(prompt, `\n`, " "))
	}
}

// installedVariants are the installed overlays rec builds.
func installedVariants(rec *recipe.Recipe, installed []string) []string {
	if !rec.IsTemplate {
		if slices.Contains(installed, rec.Name) {
			return []string{rec.Name}
		}
		return nil
	}
	t := recipe.NewTemplate(rec.TargetTemplate)
	var out []string
	for _, name := range installed {
		if _, ok := t.Match(name, rec.PH); ok {
			out = append(out, name)
		}
	}
	return out
}

func archNames(archs []recipe.Arch) []string {
	out := make([]string, len(archs))
	for i, a := range archs {
		out[i] = string(a)
	}
	return out
}
