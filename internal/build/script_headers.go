package build

import (
	"bytes"
	"fmt"
	"os"
	"strings"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/utils"
)

// readExternal reads an external build script or definition through the recipe reader, so it answers to a recipe's rules.
//   - It returns the name the file declares with #TARGET:, normalized, or "" when it declares none.
//   - The name sets the payload's /cnt/<name> prefix, and key.Role reads it to decide which dependencies count toward equivalence.
//   - A {placeholder} is refused, since an external build has no #PH: values to fill it.
func readExternal(path string) (*recipe.Recipe, string, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return nil, "", fmt.Errorf("cannot read the build script: %w", err)
	}
	rec, err := recipe.Parse(path, bytes.NewReader(text))
	if err != nil {
		return nil, "", err
	}
	if rec.IsTemplate {
		return nil, "", fmt.Errorf("%s: #TARGET: %s: an external build takes a plain name, not a {placeholder}", path, rec.TargetTemplate)
	}
	// Trimmed and checked for empty components, because key.Role splits the name
	// on "/". An empty component would quietly stop a dependency matching and
	// downgrade it to build history.
	target := strings.Trim(utils.NormalizeModule(rec.TargetTemplate), "/")
	for _, component := range strings.Split(target, "/") {
		if target != "" && component == "" {
			return nil, "", fmt.Errorf("%s: #TARGET: %s has an empty path component", path, rec.TargetTemplate)
		}
	}
	return rec, target, nil
}

// ExternalTarget returns the name an external build script or definition declares with #TARGET:, or "" when it declares none.
func ExternalTarget(path string) (string, error) {
	_, target, err := readExternal(path)
	return target, err
}
