package source

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/module"
)

var errNoRecipes = errors.New("source=dep needs the source's " + catalog.RecipesDir + "/; name the source folder, or a path with " +
	catalog.RecipesDir + "/ or " + catalog.HelpersDir + "/ in it")

// recipesDir is the recipes/ folder of the source f belongs to.
func recipesDir(f file) (string, error) {
	dir := filepath.Join(f.source, catalog.RecipesDir)
	if f.source == "" || !isDir(dir) {
		return "", errNoRecipes
	}
	return dir, nil
}

// sourceModules is every module that the recipes of f's source build.
//   - held is the text of each file the run has read, which stands for the one on disk.
//   - A recipe that cannot be read is an error, since what it offers would read as removed.
func sourceModules(f file, held map[string][]byte) ([]module.Dep, error) {
	dir, err := recipesDir(f)
	if err != nil {
		return nil, err
	}
	files, err := walk(dir, dir, KindBuild, true)
	if err != nil {
		return nil, err
	}
	var modules []module.Dep
	for _, other := range files {
		text, ok := held[other.path]
		if !ok {
			if text, err = os.ReadFile(other.path); err != nil {
				return nil, err
			}
		}
		rec, _, err := recipe.Check(other.name, text)
		if err != nil {
			return nil, fmt.Errorf("%s cannot be read, so what the source offers is not known", other.display)
		}
		for _, name := range built(rec) {
			if m, err := module.ParseDep(name); err == nil {
				modules = append(modules, m)
			}
		}
	}
	return modules, nil
}

// releases is the versions of the module name that the recipes of f's source build. None is an error.
func releases(f file, name string, held map[string][]byte) ([]string, error) {
	modules, err := sourceModules(f, held)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, m := range modules {
		if m.Name == name && m.Version != "" && !slices.Contains(out, m.Version) {
			out = append(out, m.Version)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no recipe of the source builds %s", name)
	}
	return out, nil
}

// providers is the versions that every #DEP: of doc holding {{axis}} can be filled with, from all the recipes of the source.
//   - A #DEP: that no recipe provides fails the line, and so do several that have no version in common.
func providers(f file, axis string, doc declared, held map[string][]byte) ([]string, error) {
	modules, err := sourceModules(f, held)
	if err != nil {
		return nil, err
	}

	token := "{{" + axis + "}}"
	var common []string
	first := true
	for _, dep := range doc.deps {
		prefix, suffix, ok := strings.Cut(dep.Version, token)
		if !ok {
			continue
		}
		var values []string
		for _, m := range modules {
			if m.Name != dep.Name {
				continue
			}
			value, ok := strings.CutPrefix(m.Version, prefix)
			if !ok {
				continue
			}
			if value, ok = strings.CutSuffix(value, suffix); ok && value != "" && !slices.Contains(values, value) {
				values = append(values, value)
			}
		}
		if len(values) == 0 {
			return nil, fmt.Errorf("no recipe of the source provides #DEP: %s/%s", dep.Name, dep.Version)
		}
		if first {
			common, first = values, false
			continue
		}
		common = slices.DeleteFunc(common, func(v string) bool { return !slices.Contains(values, v) })
	}
	if len(common) == 0 {
		return nil, fmt.Errorf("no version is provided for every #DEP: that uses %s", token)
	}
	return common, nil
}

// built lists the module names a recipe builds: its name, or a template filled with every value its #PH: lines list.
func built(rec *recipe.Recipe) []string {
	name := moduleOf(rec).name
	template := recipe.NewTemplate(name)
	fills := []map[string]string{{}}
	for _, axis := range template.Names() {
		var values []string
		for _, line := range rec.Axes[axis] {
			for _, v := range line.Values {
				if v != "*" && !slices.Contains(values, v) {
					values = append(values, v)
				}
			}
		}
		next := make([]map[string]string, 0, len(fills)*len(values))
		for _, fill := range fills {
			for _, v := range values {
				grown := map[string]string{axis: v}
				for k, old := range fill {
					grown[k] = old
				}
				next = append(next, grown)
			}
		}
		fills = next
	}
	if len(template.Names()) == 0 {
		return []string{name}
	}
	var out []string
	for _, fill := range fills {
		if filled, err := template.Fill(fill); err == nil {
			out = append(out, filled)
		}
	}
	return out
}
