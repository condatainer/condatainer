package mount

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/image/squashfs"
	"github.com/condatainer/condatainer/internal/utils"
)

// Resolved is a binding and the overlay file it resolved to.
type Resolved struct {
	Binding
	Path string
}

// Check reads what the bound overlay provides and returns its exact name.
//   - env= is checked against the variables the overlay exports, from its runtime document. Nothing is mounted.
//   - A bin= command is checked against <prefix>/bin, the one folder an overlay puts on PATH. A command is found when the name is a file or a symlink there.
//   - A bin= absolute path is checked at that path in the overlay, with or without a prefix. No link on the way is followed.
//   - Only a .sqf is listed for bin=. A slot that needs a command does not bind any other kind of overlay.
//   - A missing variable or command is an error that names the slot and the overlay.
//   - A slot with min= or max= refuses an overlay outside its range, and one with type= an overlay of another type.
func Check(r Resolved) (string, error) {
	rt, err := meta.ReadRuntime(r.Path)
	if err != nil {
		return "", fmt.Errorf("slot %q: %s: %w", r.Name, r.Path, err)
	}
	if r.Type != "" && rt.Type != r.Type {
		return rt.Name, fmt.Errorf("slot %q takes type=%s, and %s is type=%s", r.Name, r.Type, rt.Name, rt.Type)
	}
	if !r.InRange(rt.Name) {
		return rt.Name, fmt.Errorf("slot %q: %s is outside %s", r.Name, rt.Name, r.Range())
	}
	exports := map[string]bool{}
	for _, e := range rt.Env {
		exports[e.Key] = true
	}
	for _, v := range r.Env {
		if !exports[v] {
			return rt.Name, fmt.Errorf("slot %q: %s does not export %s", r.Name, rt.Name, v)
		}
	}
	if len(r.Bin) == 0 {
		return rt.Name, nil
	}
	if !utils.IsSqf(r.Path) {
		return rt.Name, fmt.Errorf("slot %q: bin= can only be checked in a .sqf overlay, and %s is not one", r.Name, r.Path)
	}
	dir := strings.TrimPrefix(rt.Prefix, "/") + "/bin/"
	for _, cmd := range r.Bin {
		if strings.HasPrefix(cmd, "/") {
			if !squashfs.PathExists(r.Path, cmd) {
				return rt.Name, fmt.Errorf("slot %q: %s has no %s", r.Name, rt.Name, cmd)
			}
			continue
		}
		if rt.Prefix == "" || !squashfs.PathExists(r.Path, dir+cmd) {
			return rt.Name, fmt.Errorf("slot %q: %s puts no %s on PATH", r.Name, rt.Name, cmd)
		}
	}
	return rt.Name, nil
}

// Collisions refuses two slots whose overlays export one variable that both list in env= with different values.
//   - One overlay would otherwise overwrite the other's variable. The error names the variable and both overlays.
func Collisions(rs []Resolved) error {
	type owner struct{ slot, overlay, value string }
	byVar := map[string][]owner{}
	for _, r := range rs {
		if len(r.Env) == 0 {
			continue
		}
		rt, err := meta.ReadRuntime(r.Path)
		if err != nil {
			return fmt.Errorf("slot %q: %s: %w", r.Name, r.Path, err)
		}
		for _, e := range rt.Env {
			if slices.Contains(r.Env, e.Key) {
				byVar[e.Key] = append(byVar[e.Key], owner{r.Name, rt.Name, e.Resolved(rt.Prefix)})
			}
		}
	}
	vars := make([]string, 0, len(byVar))
	for v := range byVar {
		vars = append(vars, v)
	}
	sort.Strings(vars)
	var problems []error
	for _, v := range vars {
		owners := byVar[v]
		for _, o := range owners[1:] {
			if o.value != owners[0].value {
				problems = append(problems, fmt.Errorf("slots %q and %q both export %s with different values: %s and %s",
					owners[0].slot, o.slot, v, owners[0].overlay, o.overlay))
				break
			}
		}
	}
	return errors.Join(problems...)
}

// Provides reports whether the overlay at path has what the slot needs. Nothing is reported about why not.
func Provides(d Decl, path string) bool {
	_, err := Check(Resolved{Binding: Binding{Decl: d}, Path: path})
	return err == nil
}

// Options lists the overlays that can fill the slot, sorted.
//   - A slot whose choices are not open lists exactly its choices.
//   - Otherwise the choices come first, then every installed overlay that has what the slot needs.
//   - installed maps an overlay name to its files, as the scan of installed overlays returns it. A slot with no env=, no bin= and no range lists nothing but its choices, since any overlay would fit.
//   - A slot with min= or max= lists only the installed releases in its range, and one with type= only overlays of that type.
//   - Each is listed as a user writes it, so a distro= line's overlays have no distro.
func Options(d Decl, installed map[string][]string) []string {
	out := append([]string(nil), d.Choices...)
	short := func() []string {
		for i, name := range out {
			out[i] = d.Short(name)
		}
		return out
	}
	if !d.Open && len(d.Choices) > 0 || len(d.Env) == 0 && len(d.Bin) == 0 && !d.Ranged() {
		return short()
	}
	names := make([]string, 0, len(installed))
	for name := range installed {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		// A name a distro= line would read as another overlay is not offered.
		if Covers(out, name) || len(installed[name]) == 0 || !d.InRange(name) || d.Under(name) != name {
			continue
		}
		// The copy a launch mounts is the first of the slot's type.
		path := installed[name][0]
		if d.Type != "" {
			i := slices.IndexFunc(installed[name], func(path string) bool {
				rt, err := meta.ReadRuntime(path)
				return err == nil && rt.Type == d.Type
			})
			if i < 0 {
				continue
			}
			path = installed[name][i]
		}
		if Provides(d, path) {
			out = append(out, name)
		}
	}
	return short()
}
