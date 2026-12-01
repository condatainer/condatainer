package catalog

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/utils"
)

// Have reports the versions of a name a caller already has: an image directory
// for one tool, a modulefile tree for another.
//
// It answers with versions, not with a verdict. Newest decides whether
// 1.23.1 is in samtools/1 min=1.10, so that every caller applies one rule.
type Have func(name string) []string

// Newest returns the newest version h reports for dep.Name that dep admits.
func (h Have) Newest(dep module.Dep) string {
	if h == nil {
		return ""
	}
	candidates := slices.Clone(h(dep.Name))
	slices.SortStableFunc(candidates, func(a, b string) int { return utils.CompareVersions(b, a) })
	for _, v := range candidates {
		if dep.Satisfies(v) {
			return v
		}
	}
	return ""
}

// Resolved is what SolveName found for a raw name: the concrete name it
// means, what the catalog offers for it, and what the caller already has.
type Resolved struct {
	Name      string        // concrete module name/version the raw name means
	Entry     *recipe.Entry // nil when no source provides Name
	Source    *Source
	Vars      map[string]string // set when Name came from a template
	Installed string            // the version Have reported, when one satisfies the request
}

// SolveName resolves a raw name, bare, versioned, distro-prefixed or not, to the concrete catalog module it means, or reports the catalog has none, which is the caller's Conda fallback.
//   - It never touches Conda. have and distro are supplied, never derived, so it is reachable from any caller without an import cycle.
//   - It tries raw as given first, and retries under distro/raw only once that comes up empty: using the name as typed is not a guess, a distro prefix is.
func (c Catalog) SolveName(ctx context.Context, have Have, distro, raw string) (Resolved, bool, error) {
	return c.SolveNameFor(ctx, have, have, distro, raw)
}

// IsFamily reports that the name is a template's own index key: it names a family of modules, and a variant must be chosen to get one.
func (r Resolved) IsFamily() bool {
	return r.Entry != nil && r.Entry.IsTemplate && len(r.Vars) == 0
}

// SolveNameOrFamily is SolveName that also reports a template's own index key, as a Resolved whose IsFamily is true.
//   - A concrete module always wins: the key is tried only after SolveName, with and without distro, found nothing.
//   - It serves a caller that can ask which variant is wanted. Every other caller takes SolveName, which never returns a family.
func (c Catalog) SolveNameOrFamily(ctx context.Context, have Have, distro, raw string) (Resolved, bool, error) {
	if res, found, err := c.SolveName(ctx, have, distro, raw); found || err != nil {
		return res, found, err
	}
	normalized := module.Normalize(raw)
	if normalized == "" || strings.Contains(normalized, "::") {
		return Resolved{}, false, nil
	}
	if res, found, err := c.lookupFamily(ctx, normalized); found || err != nil {
		return res, found, err
	}
	if distro != "" && strings.Count(normalized, "/") <= 1 {
		return c.lookupFamily(ctx, distro+"/"+normalized)
	}
	return Resolved{}, false, nil
}

// lookupFamily resolves name as a template's index key.
func (c Catalog) lookupFamily(ctx context.Context, name string) (Resolved, bool, error) {
	m, found, err := c.Lookup(ctx, name)
	if err != nil || !found || !m.Entry.IsTemplate || len(m.Vars) != 0 {
		return Resolved{}, false, err
	}
	return Resolved{Name: module.Normalize(name), Entry: m.Entry, Source: m.Source}, true, nil
}

// SolveNameFor is SolveName with a second Have for the auto-fill steps.
//   - have answers the exact check, so any installed name resolves as written.
//   - family answers a bare or partial name, so it can leave out a version that a shorter name must never reach.
func (c Catalog) SolveNameFor(ctx context.Context, have, family Have, distro, raw string) (Resolved, bool, error) {
	normalized := module.Normalize(raw)
	if normalized == "" || strings.Contains(normalized, "::") {
		return Resolved{}, false, nil
	}

	if res, found, err := c.solveGiven(ctx, have, family, normalized); found || err != nil {
		return res, found, err
	}
	if distro != "" && strings.Count(normalized, "/") <= 1 {
		if res, found, err := c.solveGiven(ctx, have, family, distro+"/"+normalized); found || err != nil {
			return res, found, err
		}
	}
	// A bare or partial name no recipe answered may belong to a skipped one, and then it does not fall to conda.
	if err := c.claimed(ctx, normalized); err != nil {
		return Resolved{}, false, err
	}
	return Resolved{}, false, nil
}

// solveGiven resolves name exactly as written, with no distro guessing: a complete
// module first, then, for app or os only, an auto-fill scoped by segment count (an app
// name has at most one slash, an os name two). Data never reaches an auto-fill step:
// past the exact match, a name with more segments than either pool admits is not found.
func (c Catalog) solveGiven(ctx context.Context, have, family Have, name string) (Resolved, bool, error) {
	if dep, err := module.ParseDep(name); err == nil && have != nil && dep.Version != "" && slices.Contains(have(dep.Name), dep.Version) {
		res, _, err := c.lookupExact(ctx, name)
		if errors.Is(err, ErrSkippedRecipe) {
			err = nil // an installed overlay runs without its recipe
		}
		res.Name, res.Installed = module.Normalize(name), dep.Version
		return res, true, err
	}
	// A skipped recipe leaves the fill steps to answer: an installed version runs without it, and otherwise they return the same error.
	if res, found, err := c.lookupExact(ctx, name); found || err != nil && !errors.Is(err, ErrSkippedRecipe) {
		return res, found, err
	}
	slashes := strings.Count(name, "/")
	if slashes <= 1 {
		if res, found, err := c.solveApp(ctx, family, name); found || err != nil {
			return res, found, err
		}
	}
	if slashes <= 2 {
		if res, found, err := c.solveOS(ctx, family, name); found || err != nil {
			return res, found, err
		}
	}
	return Resolved{}, false, nil
}

// lookupExact resolves name as a complete module: an exact index key, or a template whose placeholder is already filled.
//   - A bare template hit — the key exists, but nothing supplied its axis — does not count: that names a family, not a module, and is left for solveApp/solveOS to auto-fill.
//   - So a name that is also a template's key resolves to its latest version, never to the template.
func (c Catalog) lookupExact(ctx context.Context, name string) (Resolved, bool, error) {
	m, found, err := c.Lookup(ctx, name)
	if err != nil {
		return Resolved{}, false, err
	}
	if found && m.Entry.IsTemplate && len(m.Vars) == 0 {
		found = false
	}
	if !found {
		return Resolved{}, false, nil
	}
	return Resolved{Name: module.Normalize(name), Entry: m.Entry, Source: m.Source, Vars: m.Vars}, true, nil
}

// solveApp resolves name as an app, bare ("openjdk") or name/version ("openjdk/17"),
// against TypeApp candidates only: a flat sibling one segment below name, or a #PH: axis
// on a template whose #TARGET: is name/{axis}.
//
//   - have is checked first. If it answers, the catalog is never consulted: installed
//     beats a catalog lookup, and an overlay whose recipe moved keeps resolving.
//   - Only when nothing is installed does the catalog decide, and a scan that finds
//     nothing is not found.
//   - Picking the newest is safe: an app's candidates are the same tool at different
//     times, never a different tool sharing a name prefix.
func (c Catalog) solveApp(ctx context.Context, have Have, name string) (Resolved, bool, error) {
	dep, err := module.ParseDep(name)
	if err != nil {
		return Resolved{}, false, nil
	}

	installed := have.Newest(dep)
	version, fromCatalog := installed, false
	if version == "" {
		fromCatalog = true
		for key, e := range c.Entries(ctx) {
			if e.Type != artifact.TypeApp {
				continue
			}
			if rest, ok := strings.CutPrefix(key, dep.Name+"/"); ok && !strings.Contains(rest, "/") {
				version = pickNewest(dep, version, rest)
			}
			if axis, ok := versionAxis(dep.Name, e); ok {
				for _, v := range e.PH[axis] {
					version = pickNewest(dep, version, v)
				}
			}
		}
	}
	if version == "" {
		return Resolved{}, false, nil
	}

	full := dep.Name + "/" + version
	res, found, err := c.lookupExact(ctx, full)
	if err != nil && (installed == "" || !errors.Is(err, ErrSkippedRecipe)) {
		return Resolved{}, false, err
	}
	if fromCatalog && !found {
		return Resolved{}, false, nil
	}
	res.Name, res.Installed = full, installed
	return res, true, nil
}

// solveOS resolves name as an os artifact: distro/name (bare) or distro/name/version
// (partial), against the #PH: axis of the template whose #TARGET: is distro/name/{axis}.
//
//   - have is checked first, as in solveApp.
//   - Only a template's declared version list is a candidate. An os entry's second
//     component names a different app, not a version of the first, so the distro's
//     other children are never considered.
//   - A flat, versionless entry ("ubuntu24/xfce4") is a lookupExact case, and a bare
//     distro ("ubuntu24") has no template to match.
func (c Catalog) solveOS(ctx context.Context, have Have, name string) (Resolved, bool, error) {
	parts := strings.SplitN(name, "/", 3)
	if len(parts) < 2 {
		return Resolved{}, false, nil
	}
	base := parts[0] + "/" + parts[1]
	versionQuery := ""
	if len(parts) == 3 {
		versionQuery = parts[2]
	}
	dep := module.Dep{Name: base, Version: versionQuery}

	installed := have.Newest(dep)
	version, fromCatalog := installed, false
	if version == "" {
		fromCatalog = true
		for _, e := range c.Entries(ctx) {
			if axis, ok := versionAxis(base, e); ok {
				for _, v := range e.PH[axis] {
					version = pickNewest(dep, version, v)
				}
			}
		}
	}
	if version == "" {
		return Resolved{}, false, nil
	}

	full := base + "/" + version
	res, found, err := c.lookupExact(ctx, full)
	if err != nil && (installed == "" || !errors.Is(err, ErrSkippedRecipe)) {
		return Resolved{}, false, err
	}
	if fromCatalog && !found {
		return Resolved{}, false, nil
	}
	res.Name, res.Installed = full, installed
	return res, true, nil
}

// pickNewest returns candidate in place of best when it satisfies dep and
// outranks whatever best already holds.
func pickNewest(dep module.Dep, best, candidate string) string {
	if dep.Satisfies(candidate) && (best == "" || utils.CompareVersions(candidate, best) > 0) {
		return candidate
	}
	return best
}

// ShortForm reports the short form a person would type to name a concrete,
// installed name again: its bare form when it sits directly below distro,
// unchanged otherwise. The inverse of SolveName's own distro-prefix retry,
// so both read the same distro rather than one going through
// config.ResolvedDefaultDistro ambiently while the other honors a project's
// selected root.
func ShortForm(distro, name string) string {
	if distro == "" {
		return name
	}
	if bare, ok := strings.CutPrefix(name, distro+"/"); ok && bare != "" {
		return bare
	}
	return name
}

// haveFrom adapts a map keyed by installed name/version — an overlay scan, an
// index — to Have: the versions present directly below name.
func haveFrom[V any](installed map[string]V) Have {
	return func(name string) []string {
		prefix := name + "/"
		var out []string
		for key := range installed {
			version, ok := strings.CutPrefix(key, prefix)
			if !ok || version == "" || strings.Contains(version, "/") {
				continue
			}
			out = append(out, version)
		}
		return out
	}
}

// SolveInstalled resolves a raw name to something already on disk, reading no
// recipe source: an installed version always answers before the catalog does,
// so the catalog could only add candidates that are not installed. It returns
// the resolved name and the highest-priority copy of it; found is false when
// nothing installed answers. installed maps each installed name to its copies
// in search order, as an overlay scan returns it.
func SolveInstalled(ctx context.Context, installed map[string][]string, distro, raw string) (name, path string, found bool, err error) {
	res, ok, err := Catalog(nil).SolveNameFor(ctx, haveFrom(installed), haveFromReleased(installed), distro, raw)
	if err != nil || !ok {
		return "", "", false, err
	}
	copies := installed[res.Name]
	if len(copies) == 0 {
		return "", "", false, nil
	}
	return res.Name, copies[0], true, nil
}

// SolveInstalledDep is SolveInstalled for a dependency with a range: the newest installed release of its name that dep admits.
//   - The distro is tried as SolveName tries it, for a bare tool name.
//   - It takes a module.Dep rather than text, since a raw name is normalized and would read min= as a part.
func SolveInstalledDep(installed map[string][]string, distro string, dep module.Dep) (name, path string, found bool) {
	names := []string{dep.Name}
	if distro != "" && !strings.Contains(dep.Name, "/") {
		names = append(names, distro+"/"+dep.Name)
	}
	have := haveFrom(installed)
	for _, n := range names {
		d := dep
		d.Name = n
		if v := have.Newest(d); v != "" {
			if copies := installed[n+"/"+v]; len(copies) > 0 {
				return n + "/" + v, copies[0], true
			}
		}
	}
	return "", "", false
}

// haveFromReleased is haveFrom for the steps that complete a bare or partial name: only a version that starts with a digit counts.
//   - A bare or partial name reaches a released version, such as `4.6.1` or `1.24`. A name like `grch38/genome/gencode` ends in a label, so it is named in full and never completed from `grch38/genome`.
//   - The name has at most three parts, since a version holds no `/`. An exact name still resolves, through the other Have.
func haveFromReleased[V any](installed map[string]V) Have {
	all := haveFrom(installed)
	return func(name string) []string {
		var out []string
		for _, version := range all(name) {
			if version[0] >= '0' && version[0] <= '9' {
				out = append(out, version)
			}
		}
		return out
	}
}

// AxisDefaults is the default offered for each axis of a template a person leaves open, from the lists e serves.
//   - An axis a #DEP: uses as a tool's version, as star_version in star/{star_version}, offers the newest installed version its list admits, else its default=, else the newest in its list.
//   - Every other axis offers its default=, or nothing, and must be answered.
func AxisDefaults(e *recipe.Entry, have Have) map[string]string {
	out := map[string]string{}
	for axis, value := range e.PHDefault {
		out[axis] = value
	}
	for _, raw := range e.Deps {
		dep, err := module.ParseDep(raw)
		if err != nil || strings.Contains(dep.Name, "/") || len(dep.Version) < 3 || dep.Version[0] != '{' || dep.Version[len(dep.Version)-1] != '}' {
			continue
		}
		axis := dep.Version[1 : len(dep.Version)-1]
		values, ok := e.PH[axis]
		if !ok {
			continue
		}
		open := slices.Contains(values, "*")
		installed := ""
		if have != nil {
			for _, v := range have(dep.Name) {
				if (open || slices.Contains(values, v)) && (installed == "" || utils.CompareVersions(v, installed) > 0) {
					installed = v
				}
			}
		}
		switch {
		case installed != "":
			out[axis] = installed
		case out[axis] == "":
			for _, v := range values {
				if v != "*" && (out[axis] == "" || utils.CompareVersions(v, out[axis]) > 0) {
					out[axis] = v
				}
			}
		}
	}
	return out
}
