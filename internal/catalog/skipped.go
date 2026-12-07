package catalog

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
)

// ErrSkippedRecipe reports a name whose recipe could not be read. Nothing else answers for it until the recipe is fixed.
var ErrSkippedRecipe = errors.New("recipe is skipped")

// SkippedRecipe is a recipe its source could not read. It keeps the names it would have served.
type SkippedRecipe struct {
	Key    string // the index key, the recipe's path
	Target string // #TARGET: as written, "" when it could not be read
	Err    error
}

// skip records a recipe that failed to read, with the #TARGET: read alone from its text.
func skip(key string, text []byte, err error) SkippedRecipe {
	target := ""
	for _, a := range notation.Scan(text) {
		if a.Key == "#TARGET" {
			target = a.Value
			break
		}
	}
	return SkippedRecipe{Key: key, Target: target, Err: err}
}

// Claims reports whether name is one the recipe would have served.
//   - Its index key.
//   - For a template, every name its #TARGET: fits with any value, and every name under the target's fixed leading parts, the bare family name included.
//   - For a template whose #TARGET: could not be read, the names under its file name without "-template".
func (s SkippedRecipe) Claims(name string) bool {
	name = strings.TrimSuffix(module.Normalize(name), "/")
	if name == s.Key {
		return true
	}
	if strings.Contains(s.Target, "{{") {
		t := recipe.NewTemplate(s.Target)
		open := map[string][]string{}
		for _, token := range t.Names() {
			open[token] = []string{"*"}
		}
		if _, ok := t.Match(name, open); ok {
			return true
		}
		return underFamily(name, t.LeadingLiteral())
	}
	if family, ok := strings.CutSuffix(s.Key, "-template"); ok && s.Target == "" {
		return underFamily(name, family+"/")
	}
	return false
}

// underFamily reports whether name is the family that leading opens, or a name under it.
func underFamily(name, leading string) bool {
	family, ok := strings.CutSuffix(leading, "/")
	return ok && family != "" && (name == family || strings.HasPrefix(name, leading))
}

// claimError is the error a lookup of a claimed name returns.
func (s SkippedRecipe) claimError(name string) error {
	name = strings.TrimSuffix(name, "/")
	var bad *notation.FileError
	if errors.As(s.Err, &bad) {
		return utils.Refuse(ErrSkippedRecipe, "%s cannot be used until its recipe is fixed:\n%s", name, bad.Lines())
	}
	return fmt.Errorf("%w: %s: its recipe %s cannot be read: %w", ErrSkippedRecipe, name, s.Key, s.Err)
}

// claimed returns the error of the first skipped recipe of s that claims name, or nil.
func (s *Source) claimed(name string) error {
	for _, skipped := range s.Skipped {
		if skipped.Claims(name) {
			return skipped.claimError(name)
		}
	}
	return nil
}

// claimed returns the error of the first skipped recipe in search order that claims name, or nil.
func (c Catalog) claimed(ctx context.Context, name string) error {
	for _, s := range c {
		if _, err := s.Entries(ctx); err != nil {
			continue
		}
		if err := s.claimed(name); err != nil {
			return err
		}
	}
	return nil
}
