package catalog

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/lifecycle"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
)

// ErrSkippedRecipe reports a name whose recipe this client cannot use: it does not read, or it needs a newer client. Nothing else answers for it.
var ErrSkippedRecipe = errors.New("recipe is skipped")

// SkippedRecipe is a recipe this client cannot use. It keeps the names it would have served.
type SkippedRecipe struct {
	Key    string // the index key, the recipe's path
	Target string // #TARGET: as written, "" when it could not be read
	Err    error
	Folder bool // Key is a folder that does not read, so the names below it are not known
	// Newer is set for a recipe that needs a newer client. It holds what a list shows: the path, description, URL, target and minimum.
	Newer *recipe.Entry
}

// tooNew reports whether the client is too old for a recipe with this minimum. A local build never is.
func tooNew(min string) bool {
	return min != "" && lifecycle.Against(min) == lifecycle.Below
}

// skip records a recipe that failed to read. #TARGET:, and what a too-new recipe is listed with, are read alone from its text.
func skip(path string, text []byte, err error) SkippedRecipe {
	e := &recipe.Entry{Path: path}
	for _, a := range notation.Scan(text) {
		switch a.Key {
		case "#TARGET":
			if e.TargetTemplate == "" {
				e.TargetTemplate = a.Value
			}
		case "#DESC":
			e.Description = a.Value
		case "#URL":
			e.URL = a.Value
		}
	}
	key := recipe.Key(path)
	if min, _, _ := notation.MinVersion(text); tooNew(min) {
		e.MinVersion = min
		return skipNewer(key, e)
	}
	return SkippedRecipe{Key: key, Target: e.TargetTemplate, Err: err}
}

// skipFolder records a folder of recipes that failed to read.
func skipFolder(path string, err error) SkippedRecipe {
	return SkippedRecipe{Key: recipe.Key(path), Folder: true, Err: err}
}

// skipNewer records a recipe that needs a newer client.
func skipNewer(key string, e *recipe.Entry) SkippedRecipe {
	e.Derive(key)
	return SkippedRecipe{Key: key, Target: e.TargetTemplate, Err: notation.NeedsNewer(e.MinVersion), Newer: e}
}

// Claims reports whether name is one the recipe would have served.
//   - Its index key, and for a folder every name below it.
//   - For a template, every name its #TARGET: fits with any value, and every name under the target's fixed leading parts, the bare family name included.
//   - For a template whose #TARGET: could not be read, the names under its file name without "-template".
func (s SkippedRecipe) Claims(name string) bool {
	name = strings.TrimSuffix(module.Normalize(name), "/")
	if name == s.Key {
		return true
	}
	if s.Folder {
		return strings.HasPrefix(name, s.Key+"/")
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
	if s.Newer != nil {
		return utils.Refuse(ErrSkippedRecipe, "%s %w", name, notation.NeedsNewer(s.Newer.MinVersion))
	}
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

// heldPool is the names the skipped plain recipes of c hold. With newer, only those that need a newer client.
func (c Catalog) heldPool(ctx context.Context, newer bool) module.Pool {
	keys := map[string]bool{}
	for _, s := range c {
		if _, err := s.Entries(ctx); err != nil {
			continue
		}
		for _, skipped := range s.Skipped {
			if !strings.Contains(skipped.Target, "{{") && (!newer || skipped.Newer != nil) {
				keys[skipped.Key] = true
			}
		}
	}
	return module.Pool{
		Has:      func(d module.Dep) (bool, error) { return keys[d.NameVersion()], nil },
		Versions: module.HaveFrom(keys),
	}
}

// Held returns the refusal of a name that no usable recipe answered and a skipped one holds, or nil. Such a name does not fall to conda.
//   - A template holds the names its #TARGET: fits, as written and under distro.
//   - A plain recipe holds its name, and the bare and partial names that reach it, as completion would.
func (c Catalog) Held(ctx context.Context, distro string, want module.Dep) error {
	name := want.NameVersion()
	if err := c.claimed(ctx, name); err != nil {
		return err
	}
	m, found, err := module.Complete(want, distro, c.heldPool(ctx, false))
	if err != nil {
		return err
	}
	if found {
		return c.claimed(ctx, m.Name)
	}
	if distro != "" && strings.Count(name, "/") <= 1 {
		return c.claimed(ctx, distro+"/"+name)
	}
	return nil
}

// Passed names the newest recipe that want reaches, needs a newer client and is newer than chosen, with the release it needs.
//   - chosen is the name/version that answered want. A name written as chosen passes nothing over.
func (c Catalog) Passed(ctx context.Context, distro string, want module.Dep, chosen string) (name, release string, ok bool) {
	slash := strings.LastIndex(chosen, "/")
	if slash < 0 || want.NameVersion() == chosen {
		return "", "", false
	}
	m, found, err := module.Complete(want, distro, c.heldPool(ctx, true))
	if err != nil || !found {
		return "", "", false
	}
	version, under := strings.CutPrefix(m.Name, chosen[:slash+1])
	if !under || utils.CompareVersions(version, chosen[slash+1:]) <= 0 {
		return "", "", false
	}
	for _, s := range c {
		for _, skipped := range s.Skipped {
			if skipped.Key == m.Name && skipped.Newer != nil {
				return m.Name, skipped.Newer.MinVersion, true
			}
		}
	}
	return "", "", false
}
