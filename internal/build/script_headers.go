package build

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/module"
)

// readExternal reads an external build script or definition through the recipe reader, so it answers to a recipe's rules.
//   - It returns the name the file declares with #TARGET:, normalized, or "" when it declares none.
//   - The name sets the payload's /cnt/<name> prefix, and key.Role reads it to decide which dependencies count toward equivalence.
//   - A {{placeholder}} is refused, since an external build has no #PH: values to fill it.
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
		return nil, "", fmt.Errorf("#TARGET: %s: an external build takes a plain name, not a {{placeholder}}", rec.TargetTemplate)
	}
	target := strings.Trim(module.Normalize(rec.TargetTemplate), "/")
	if target != "" {
		if err := module.CheckName(target, false); err != nil {
			return nil, "", fmt.Errorf("#TARGET: %s: %w", rec.TargetTemplate, err)
		}
	}
	return rec, target, nil
}

// ErrSourcePath marks a build file Apptainer cannot bind into the build: it splits a --bind value at commas and colons.
var ErrSourcePath = errors.New("the path of a build file cannot contain a comma or a colon")

// checkSourcePath refuses a script or Conda file whose path cannot be bound. A definition is not bound. The caller names the file.
func checkSourcePath(path string) error {
	if abs, err := filepath.Abs(path); err == nil && strings.ContainsAny(abs, ",:") {
		return ErrSourcePath
	}
	return nil
}

// ExternalTarget returns the name an external build script or definition declares with #TARGET:, or "" when it declares none.
func ExternalTarget(path string) (string, error) {
	_, target, err := readExternal(path)
	return target, err
}
