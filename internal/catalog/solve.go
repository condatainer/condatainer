package catalog

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/utils"
)

// Resolved is what SolveName found for a raw name: the concrete name it
// means, what the catalog offers for it, and what the caller already has.
type Resolved struct {
	Name      string        // concrete module name/version the raw name means
	Entry     *recipe.Entry // nil when no source provides Name
	Source    *Source
	Vars      map[string]string // set when Name came from a template
	Installed string            // the installed version, when what is installed answers the request
}

// SolveName resolves a raw name, bare, versioned, distro-prefixed or not, to the concrete catalog module it means, or reports the catalog has none, which is the caller's Conda fallback.
//   - It never touches Conda. have and distro are supplied, never derived, so it is reachable from any caller without an import cycle.
//   - The completion is module.Complete over what is installed and then what the recipes offer. An installed name that is written in full resolves as written.
func (c Catalog) SolveName(ctx context.Context, have module.Have, distro, raw string) (Resolved, bool, error) {
	normalized := module.Normalize(raw)
	if normalized == "" || strings.Contains(normalized, "::") {
		return Resolved{}, false, nil
	}
	want, err := module.ParseDep(normalized)
	if err != nil {
		return Resolved{}, false, nil
	}
	return c.SolveDep(ctx, have, distro, want)
}

// SolveDep is SolveName for a dependency already read, which may have a range: min= and max= bound what completion reaches.
//   - With type=, only the recipes answer, by the type the index records. have holds versions, which say no type.
func (c Catalog) SolveDep(ctx context.Context, have module.Have, distro string, want module.Dep) (Resolved, bool, error) {
	installed := module.Pool{
		Has: func(d module.Dep) (bool, error) {
			return !d.Ranged() && d.Version != "" && have != nil && slices.Contains(have(d.Name), d.Version), nil
		},
		Released: have.Released(),
	}
	offered := module.Pool{
		// A skipped recipe leaves the fill steps to answer: an installed version runs without it, and otherwise they refuse.
		Has: func(d module.Dep) (bool, error) {
			if d.Ranged() {
				return false, nil
			}
			_, found, err := c.lookupExact(ctx, d.NameVersion())
			if errors.Is(err, ErrSkippedRecipe) {
				err = nil
			}
			return found, err
		},
		Released: c.Offered(ctx).Released(),
		Confirm: func(name string) (bool, error) {
			_, found, err := c.lookupExact(ctx, name)
			return found, err
		},
	}
	if want.Type != "" {
		installed.Admit = func(string) (bool, error) { return false, nil }
		offered.Admit = func(name string) (bool, error) {
			res, found, err := c.lookupExact(ctx, name)
			if errors.Is(err, ErrSkippedRecipe) {
				err = nil
			}
			return found && res.Entry.Type == want.Type, err
		}
	}
	const fromInstalled = 0
	m, found, err := module.Complete(want, distro, installed, offered)
	if err != nil {
		return Resolved{}, false, err
	}
	if !found {
		return Resolved{}, false, c.Held(ctx, distro, want)
	}
	res, _, err := c.lookupExact(ctx, m.Name)
	if m.Pool == fromInstalled && errors.Is(err, ErrSkippedRecipe) {
		err = nil // an installed overlay runs without its recipe
	}
	if err != nil {
		return Resolved{}, false, err
	}
	res.Name = m.Name
	if m.Pool == fromInstalled {
		res.Installed = m.Name[strings.LastIndex(m.Name, "/")+1:]
	}
	return res, true, nil
}

// Offered is what the recipes offer below a name, as a module.Have.
//   - A version a skipped recipe claims is left out, so an older one answers a shorter name.
func (c Catalog) Offered(ctx context.Context) module.Have {
	return func(name string) []string {
		versions, err := c.Versions(ctx, name)
		if err != nil {
			return nil
		}
		return slices.DeleteFunc(versions, func(v string) bool {
			if c.claimed(ctx, name+"/"+v) == nil {
				return false
			}
			// A usable recipe of an earlier source, or the same one, still answers.
			_, _, err := c.Lookup(ctx, name+"/"+v)
			return errors.Is(err, ErrSkippedRecipe)
		})
	}
}

// IsFamily reports that the name is a template's own index key: it names a family of modules, and a variant must be chosen to get one.
func (r Resolved) IsFamily() bool {
	return r.Entry != nil && r.Entry.IsTemplate && len(r.Vars) == 0
}

// SolveNameOrFamily is SolveName that also reports a template's own index key, as a Resolved whose IsFamily is true.
//   - A concrete module always wins: the key is tried only after SolveName, with and without distro, found nothing.
//   - It serves a caller that can ask which variant is wanted. Every other caller takes SolveName, which never returns a family.
func (c Catalog) SolveNameOrFamily(ctx context.Context, have module.Have, distro, raw string) (Resolved, bool, error) {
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

// lookupExact resolves name as a complete module: an exact index key, or a template whose placeholder is already filled.
//   - A bare template hit — the key exists, but nothing supplied its axis — does not count: that names a family, not a module, and is left for completion to fill.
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

// AxisDefaults is the default offered for each axis of a template a person leaves open, from the lists e serves.
//   - An axis a #DEP: uses as a tool's version, as star_version in star/{{star_version}}, offers the newest installed version its list admits, else its default=, else the newest in its list.
//   - Every other axis offers its default=, or nothing, and must be answered.
func AxisDefaults(e *recipe.Entry, have module.Have) map[string]string {
	out := map[string]string{}
	for axis, value := range e.PHDefault {
		out[axis] = value
	}
	for _, raw := range e.Deps {
		dep, err := module.ParseDep(raw)
		if err != nil || strings.Contains(dep.Name, "/") || !strings.HasPrefix(dep.Version, "{{") || !strings.HasSuffix(dep.Version, "}}") || len(dep.Version) < 5 {
			continue
		}
		axis := dep.Version[2 : len(dep.Version)-2]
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
