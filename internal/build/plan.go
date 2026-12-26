package build

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/module"
)

// depNode is one module in a dependency plan.
type depNode struct {
	Dep    module.Dep
	Entry  *recipe.Entry // nil when no source provides it
	Source *catalog.Source
	Vars   map[string]string // set when the name came from a template

	// Installed is the version Have reported, when one satisfies the dep.
	Installed string
}

// Name is the module path this node resolves to. The range is not part of
// it: "min=1.16" selected the version, it does not name the module.
func (n depNode) Name() string {
	if n.Entry != nil && !n.Entry.IsTemplate {
		return n.Entry.Name
	}
	if n.Dep.Version == "" {
		return n.Dep.Name
	}
	return n.Dep.Name + "/" + n.Dep.Version
}

// ErrDataRange reports a min= or max= on a #DEP: that names a data overlay, whose last part is a label, not a version.
var ErrDataRange = errors.New("min= and max= bound a version, and a data overlay has no versions")

// ErrNoPackage reports a name that no source and no conda channel has.
var ErrNoPackage = errors.New("no source or conda channel has it")

// CondaVersions lists the versions conda's channels offer for a name the sources did not answer. A package no channel has is ErrNoPackage.
func CondaVersions(ctx context.Context, name string) ([]string, error) {
	versions, err := conda.Versions(ctx, name)
	if errors.Is(err, conda.ErrNoPackage) {
		return nil, ErrNoPackage
	}
	return versions, err
}

// depPlan is a build order and the subset of it still to act on.
type depPlan struct {
	Order   []depNode // topological, dependencies first
	Missing []depNode // the nodes to build, pull or hand to a fallback

	// Resolved maps each #DEP: as written, in its module.Dep form, to the node it resolved to.
	Resolved map[string]string
}

// fileRoot is a script given as a file: its name and the #DEP: it declares.
type fileRoot struct {
	name string
	deps []string
}

// resolveDeps walks the dependency graph of roots and files and returns it in build order.
//   - It runs over Entry, so a whole tree is computed from the index without fetching a recipe.
//   - A node no source provides carries a nil Entry rather than failing the walk — that is the normal path for a conda package.
//   - A file's name is not looked up, and its own node is not in the order.
func resolveDeps(ctx context.Context, cat catalog.Catalog, roots []string, have module.Have, files ...fileRoot) (*depPlan, error) {
	r := newResolver(cat, have)
	for _, root := range roots {
		dep, err := module.ParseDep(root)
		if err != nil {
			return nil, err
		}
		if err := r.visit(ctx, dep, nil, ""); err != nil {
			return nil, err
		}
	}

	for _, file := range files {
		if err := r.visitFile(ctx, file); err != nil {
			return nil, err
		}
	}

	plan := &depPlan{Order: r.order, Resolved: r.resolved}
	for _, n := range r.order {
		if n.Installed == "" {
			plan.Missing = append(plan.Missing, n)
		}
	}
	return plan, nil
}

func newResolver(cat catalog.Catalog, have module.Have) *resolver {
	return &resolver{cat: cat, have: have, placed: map[string]string{}, onStack: map[string]bool{}, resolved: map[string]string{}}
}

type resolver struct {
	cat      catalog.Catalog
	have     module.Have
	placed   map[string]string // the node each name/version as written resolved to
	onStack  map[string]bool
	order    []depNode
	stack    []string
	resolved map[string]string
	listed   map[string][]string // conda's versions, one listing per package
}

// visit resolves one dep and everything below it, appending in dependency-first
// order. vars carries the parent's expansion, since a template dep is
// substituted before it has a name at all. parent is the name that depended on
// this one, empty for a root.
func (r *resolver) visit(ctx context.Context, dep module.Dep, vars map[string]string, parent string) error {
	name := recipe.ReplaceVars(dep.String(), vars)
	dep, err := module.ParseDep(name)
	if err != nil {
		return err
	}
	key := dep.Name + "/" + dep.Version

	if r.onStack[key] {
		return fmt.Errorf("dependency cycle: %s", strings.Join(append(r.stack, key), " -> "))
	}
	if name, ok := r.placed[key]; ok {
		r.resolved[dep.String()] = name
		return nil // diamond: already placed, and placed before its dependents
	}

	node, err := r.resolveOne(ctx, dep, parent == "")
	if err != nil {
		if parent != "" {
			err = fmt.Errorf("%w (needed by %s)", err, parent)
		}
		return err
	}
	if dep.Ranged() && node.Entry != nil && node.Entry.Type == artifact.TypeData {
		return fmt.Errorf("%w: #DEP: %s in %s", ErrDataRange, dep, parent)
	}
	// Refused from the index, before any recipe is fetched: a build that cannot
	// run here is not worth starting the ones before it.
	if node.Entry != nil && node.Installed == "" {
		if err := node.Entry.BuildableOn(planArch(ctx)); err != nil {
			if parent != "" {
				err = fmt.Errorf("%w (needed by %s)", err, parent)
			}
			return err
		}
	}

	r.onStack[key], r.stack = true, append(r.stack, key)
	if node.Entry != nil && node.Installed == "" {
		for _, raw := range node.Entry.Deps {
			child, err := module.ParseDep(raw)
			if err != nil {
				return err
			}
			if err := r.visit(ctx, child, node.Vars, key); err != nil {
				return err
			}
		}
	}
	r.onStack[key], r.stack = false, r.stack[:len(r.stack)-1]

	r.placed[key] = node.Name()
	r.resolved[dep.String()] = node.Name()
	r.order = append(r.order, node)
	return nil
}

// visitFile resolves what a file declares, with its name on the stack so that a dependency leading back to it is a cycle.
func (r *resolver) visitFile(ctx context.Context, file fileRoot) error {
	r.onStack[file.name], r.stack = true, append(r.stack, file.name)
	for _, raw := range file.deps {
		dep, err := module.ParseDep(raw)
		if err != nil {
			return err
		}
		if err := r.visit(ctx, dep, nil, file.name); err != nil {
			return err
		}
	}
	r.onStack[file.name], r.stack = false, r.stack[:len(r.stack)-1]
	return nil
}

// ReleaseFor names the release a dependency with a range, written by a run script or a helper, gets when nothing installed satisfies it.
//   - The recipes answer first, as SolveName completes a name, so a bare name reaches the one under distro.
//   - With no recipe under either name it is the release conda's channels list, as a recipe's #DEP: resolves. A name with a slash is not a conda package: it comes back as written, and a range on it is conda.ErrNoRelease.
//   - With type=, only a recipe of that type answers, and conda only type=app for a name no recipe offers.
//   - An error names no dependency. The caller prints the declaration.
func ReleaseFor(ctx context.Context, cat catalog.Catalog, distro string, dep module.Dep) (string, error) {
	res, found, err := cat.SolveDep(ctx, nil, distro, dep)
	if err != nil {
		return "", err
	}
	if found {
		return res.Name, nil
	}
	if dep.Type != "" {
		// A recipe of another type under the name is what `create` would build, so conda does not answer it.
		untyped := dep
		untyped.Type = ""
		_, offered, err := cat.SolveDep(ctx, nil, distro, untyped)
		if err != nil {
			return "", err
		}
		if offered || dep.Type != artifact.TypeApp || strings.Contains(dep.Name, "/") {
			return "", fmt.Errorf("no recipe offers it as type=%s", dep.Type)
		}
		dep = untyped
	}
	if strings.Contains(dep.Name, "/") {
		if dep.Ranged() {
			return "", conda.ErrNoRelease
		}
		return dep.NameVersion(), nil
	}
	v, err := newResolver(cat, nil).condaRelease(ctx, dep)
	if err != nil {
		return "", err
	}
	return dep.Name + "/" + v, nil
}

// OfferedRelease is ReleaseFor for a declaration as written, over the configured sources.
func OfferedRelease(ctx context.Context, distro, declaration string) (string, error) {
	dep, err := module.ParseDep(declaration)
	if err != nil {
		return "", err
	}
	cat, err := config.OpenCatalog(ctx)
	if err != nil {
		return "", err
	}
	return ReleaseFor(ctx, cat, distro, dep)
}

// resolveOne picks the release a dep gets and finds what provides it.
//   - The newest installed in range, so an installed release is reused and nothing rebuilds the moment upstream moves.
//   - Then the version as written, when a source has that exact name.
//   - Then the newest a source offers in range.
//   - Then, for a #DEP: of a tool, the release conda's channels list (conda.Release). Nothing listed is conda.ErrNoRelease, since there is no release to name the overlay after.
//   - A root was resolved from what a person typed, so it never reaches conda here, and a node no source provides is the caller's conda build.
//   - A version a recipe cannot be used for is passed over. A #DEP: that nothing else answers is refused with why, and never falls to conda.
func (r *resolver) resolveOne(ctx context.Context, dep module.Dep, root bool) (depNode, error) {
	node := depNode{Dep: dep}

	if v := r.have.Newest(dep); v != "" {
		node.Installed, node.Dep.Version = v, v
	}

	m, found, err := r.cat.Lookup(ctx, dep.Name+"/"+node.Dep.Version)
	// An installed overlay runs without its recipe, and another version may answer a #DEP:.
	if errors.Is(err, catalog.ErrSkippedRecipe) && (node.Installed != "" || !root) {
		err = nil
	}
	if err != nil {
		return node, err
	}
	if !found && node.Installed == "" {
		if v := r.newestAvailable(ctx, dep); v != "" {
			node.Dep.Version = v
			m, found, err = r.cat.Lookup(ctx, dep.Name+"/"+v)
			if err != nil {
				return node, err
			}
		}
	}
	if found {
		node.Entry, node.Source, node.Vars = m.Entry, m.Source, m.Vars
		if node.Installed == "" && !root {
			if name, release, ok := r.cat.Passed(ctx, "", dep, dep.Name+"/"+node.Dep.Version); ok {
				logging.FromContext(ctx).Info(fmt.Sprintf("Skipped %s: needs CNT %s", name, release), "kind", "note")
			}
		}
		return node, nil
	}
	if node.Installed != "" || root {
		return node, nil
	}
	if err := r.cat.Held(ctx, "", dep); err != nil {
		return node, err
	}
	if !strings.Contains(dep.Name, "/") {
		v, err := r.newestConda(ctx, dep)
		if err != nil {
			return node, err
		}
		node.Dep.Version = v
	}
	return node, nil
}

// newestConda is condaRelease for a #DEP: of a recipe or script, so a miss names the declaration.
func (r *resolver) newestConda(ctx context.Context, dep module.Dep) (string, error) {
	v, err := r.condaRelease(ctx, dep)
	if err != nil {
		return "", fmt.Errorf("#DEP: %s: %w", dep, err)
	}
	return v, nil
}

// condaRelease returns the version conda's channels list that dep means, listing a package once per resolver.
func (r *resolver) condaRelease(ctx context.Context, dep module.Dep) (string, error) {
	versions, ok := r.listed[dep.Name]
	if !ok {
		var err error
		if versions, err = CondaVersions(ctx, dep.Name); err != nil {
			return "", err
		}
		if r.listed == nil {
			r.listed = map[string][]string{}
		}
		r.listed[dep.Name] = versions
	}
	return conda.Release(dep, versions)
}

// newestAvailable returns the newest version the catalog offers in range.
func (r *resolver) newestAvailable(ctx context.Context, dep module.Dep) string {
	return r.cat.Offered(ctx).Newest(dep)
}
