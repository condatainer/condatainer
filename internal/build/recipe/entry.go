package recipe

import (
	"fmt"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/notation"
)

// Entry is what the index records about a recipe: enough to resolve a name and
// walk the dependency graph without fetching anything.
type Entry struct {
	Name           string                `json:"-"` // the index key
	Path           string                `json:"path"`
	TypeOverride   artifact.Type         `json:"type,omitempty"` // #TYPE: when it differs from DeriveType, which nothing could rebuild
	Description    string                `json:"description,omitempty"`
	URL            string                `json:"url,omitempty"`
	Deps           []string              `json:"deps,omitempty"` // #DEP: order, as written
	Arch           []Arch                `json:"arch,omitempty"` // where it builds; empty means any architecture
	TargetTemplate string                `json:"target_template,omitempty"`
	Axes           map[string][]AxisLine `json:"ph,omitempty"`          // the #PH: lines as written, by axis
	EnvNames       []string              `json:"env,omitempty"`         // the variables the #ENV: lines export, in order
	MinVersion     string                `json:"min_version,omitempty"` // #MIN_VERSION:, the oldest client the recipe is for

	// Type and IsTemplate are set when an entry is read, from what it stores. Expand clears IsTemplate on a variant, which keeps the target as written.
	Type       artifact.Type `json:"-"`
	IsTemplate bool          `json:"-"`

	// PH and PHDefault are each axis's list and default as one machine sees them, filled by ForArch and Expand.
	PH        map[string][]string `json:"-"` // value order is load-bearing, key order is not
	PHDefault map[string]string   `json:"-"` // an axis's default=, as written
}

// AxisLine is one #PH: line: the machines its list is for, the list, its default=, and its sort=.
type AxisLine struct {
	Arch    []Arch        `json:"arch,omitempty"` // empty is every machine the recipe builds for
	Values  []string      `json:"values"`
	Default string        `json:"default,omitempty"`
	Sort    notation.Sort `json:"-"` // the order the list declares, which lint checks
	Line    int           `json:"-"`
}

// For reports whether the line's list is the one a machine of arch sees.
func (l AxisLine) For(arch string) bool {
	return len(l.Arch) == 0 || slices.Contains(l.Arch, Arch(arch))
}

// ForArch is the entry as a machine of arch sees it, with PH and PHDefault filled from the lines for arch.
//   - An axis with no line for arch is empty, and matches no name.
//   - Axes is kept, so a lookup can tell a value of another machine from an unknown one.
func (e *Entry) ForArch(arch string) *Entry {
	if len(e.Axes) == 0 {
		return e
	}
	out := *e
	out.PH = make(map[string][]string, len(e.Axes))
	out.PHDefault = nil
	for name, lines := range e.Axes {
		out.PH[name] = []string{}
		for _, line := range lines {
			if !line.For(arch) {
				continue
			}
			out.PH[name] = line.Values
			if line.Default != "" {
				if out.PHDefault == nil {
					out.PHDefault = map[string]string{}
				}
				out.PHDefault[name] = line.Default
			}
		}
	}
	return &out
}

// axisArches lists the architectures the #PH: lines name with arch=, in order.
func (e *Entry) axisArches() []Arch {
	var out []Arch
	for _, lines := range e.Axes {
		for _, line := range lines {
			for _, arch := range line.Arch {
				if !slices.Contains(out, arch) {
					out = append(out, arch)
				}
			}
		}
	}
	slices.Sort(out)
	return out
}

// OfferedElsewhere reports a name that only the #PH: lists of other architectures give, as ErrUnsupportedArch, and nil otherwise.
//   - It answers for a template whose #PH: lines name architectures. A miss here would let a later source build a version the recipe withholds from arch.
func (e *Entry) OfferedElsewhere(name, arch string) error {
	if !e.IsTemplate {
		return nil
	}
	var others []Arch
	for _, other := range e.axisArches() {
		if string(other) == arch {
			continue
		}
		if _, ok := NewTemplate(e.TargetTemplate).Match(name, e.ForArch(string(other)).PH); ok {
			others = append(others, other)
		}
	}
	if len(others) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s is offered for %s only; this machine is %s", ErrUnsupportedArch, name, joinArch(others), arch)
}

// Noarch reports whether the recipe declares its result portable.
func (e *Entry) Noarch() bool { return slices.Contains(e.Arch, ArchNoarch) }

// BuildableOn reports whether the recipe may be built on arch.
//   - A recipe with no #INPUT: builds anywhere, and so does a noarch one.
//   - A list names the architectures it builds on.
func (e *Entry) BuildableOn(arch string) error {
	if len(e.Arch) == 0 || e.Noarch() || slices.Contains(e.Arch, Arch(arch)) {
		return nil
	}
	return fmt.Errorf("%w: %s builds on %s only; this machine is %s",
		ErrUnsupportedArch, e.Name, joinArch(e.Arch), arch)
}

// Derive fills what an index entry does not store, since it is derivable.
//   - The name is the index key.
//   - The type is DeriveType's, unless the entry stores a #TYPE: that differs.
//   - It is a template when its target has a token.
func (e *Entry) Derive(name string) {
	e.Name = name
	e.Type = e.TypeOverride
	if e.Type == "" {
		e.Type = DeriveType(name, e.TargetTemplate, strings.HasSuffix(e.Path, ".def"), "")
	}
	e.IsTemplate = isTemplateTarget(e.TargetTemplate)
}

// isTemplateTarget reports whether a #TARGET: makes a template: it has a {{token}}. A target with none, as orad/2.7.0, names one module.
func isTemplateTarget(target string) bool {
	return placeholderToken.MatchString(target)
}
