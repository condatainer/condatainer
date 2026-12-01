package module

import (
	"errors"
	"fmt"
	"strings"

	"github.com/condatainer/condatainer/internal/utils"
)

// ErrEmptyDep is returned by ParseDep for a blank dependency.
var ErrEmptyDep = errors.New("empty dependency")

// ErrDepOption is returned by ParseDep for a word after the name that is not one min= or one max=.
var ErrDepOption = errors.New("a dependency takes only min= and max= after its name, each once")

// ErrDepRange is returned by CheckRange for a min= or max= that no version of the dep could meet.
var ErrDepRange = errors.New("the range admits no version")

// Dep is one #DEP: edge: a name, the version family it admits, and an inclusive floor and ceiling.
//   - The version is a partial match, never a bound: "samtools/1" admits 1.x.
//   - Min and Max each admit their own family, so Max "1.25" admits 1.25.3 and not 1.26.
type Dep struct {
	Name    string // module name, e.g. "star" or "grch38/genome"
	Version string // the version family; empty when the dep names none
	Min     string // the floor from min=; empty when there is none
	Max     string // the ceiling from max=; empty when there is none
}

// String renders the dep back to its #DEP: form, which ParseDep reads.
func (d Dep) String() string {
	s := d.NameVersion()
	if d.Min != "" {
		s += " min=" + d.Min
	}
	if d.Max != "" {
		s += " max=" + d.Max
	}
	return s
}

// Ranged reports whether the dep has a min= or a max=.
func (d Dep) Ranged() bool { return d.Min != "" || d.Max != "" }

// NameVersion is the module path without the floor: what names an artifact,
// as against what a dep will accept.
func (d Dep) NameVersion() string {
	if d.Version == "" {
		return d.Name
	}
	return d.Name + "/" + d.Version
}

// Normalize folds the spellings of one module into name/version form, converting = and -- to / and trimming space.
//   - A trailing @<identity> survives: @ separates a name from an identity, never a version.
//   - Exported because it decides what a name is: index keys use this form, so a second implementation elsewhere would make one string resolve two ways.
func Normalize(nameVersion string) string {
	nv := strings.TrimSpace(nameVersion)
	nv = strings.ReplaceAll(nv, "--", "/")
	return strings.ReplaceAll(nv, "=", "/")
}

// ParseDep parses a dependency in its #DEP: form, such as "samtools/1 min=1.10 max=1.25".
//   - The last path component is the version, so a template dep keeps its token there.
//   - It checks no character rule. It also reads installed names and the text the build passes on.
func ParseDep(raw string) (Dep, error) {
	words := strings.Fields(raw)
	if len(words) == 0 {
		return Dep{}, ErrEmptyDep
	}
	d := Dep{Name: Normalize(words[0])}
	for _, w := range words[1:] {
		key, value, _ := strings.Cut(w, "=")
		var bound *string
		switch key {
		case "min":
			bound = &d.Min
		case "max":
			bound = &d.Max
		}
		if bound == nil || value == "" || *bound != "" {
			return Dep{}, fmt.Errorf("%w: %s", ErrDepOption, raw)
		}
		*bound = value
	}
	if i := strings.LastIndex(d.Name, "/"); i >= 0 {
		d.Name, d.Version = d.Name[:i], d.Name[i+1:]
	}
	return d, nil
}

// Satisfies reports whether version falls in the range the dep admits.
//   - Version admits itself and every version it is a dot-component prefix of: "17" admits "17.0.18", the family match Conda's MatchSpec gives a bare "=17".
//   - Min admits version at or above it. Max admits version at or below it, and its own family.
func (d Dep) Satisfies(version string) bool {
	switch {
	case d.Version != "" && !versionHasPrefix(version, d.Version):
		return false
	case d.Min != "" && utils.CompareVersions(version, d.Min) < 0:
		return false
	case d.Max != "" && utils.CompareVersions(version, d.Max) > 0 && !versionHasPrefix(version, d.Max):
		return false
	}
	return true
}

// CheckRange refuses a min= or max= that no version could meet: one outside the version's family, or a floor above the ceiling.
func (d Dep) CheckRange() error {
	for _, bound := range []struct{ key, value string }{{"min", d.Min}, {"max", d.Max}} {
		if bound.value != "" && d.Version != "" && !versionHasPrefix(bound.value, d.Version) {
			return fmt.Errorf("%w: %s=%s is outside %s", ErrDepRange, bound.key, bound.value, d.NameVersion())
		}
	}
	if d.Min != "" && d.Max != "" && utils.CompareVersions(d.Min, d.Max) > 0 && !versionHasPrefix(d.Min, d.Max) {
		return fmt.Errorf("%w: min=%s is above max=%s", ErrDepRange, d.Min, d.Max)
	}
	return nil
}

// versionHasPrefix reports whether every dot-separated component of prefix
// equals the corresponding component of version, in order. A full version is
// trivially its own prefix, so this subsumes equality rather than replacing
// it — only a genuinely shorter spec ("17", "17.0") gains new matches.
func versionHasPrefix(version, prefix string) bool {
	vParts := strings.Split(version, ".")
	pParts := strings.Split(prefix, ".")
	if len(pParts) > len(vParts) {
		return false
	}
	for i, p := range pParts {
		if vParts[i] != p {
			return false
		}
	}
	return true
}

// IsPathDep reports whether a #DEP: value names an overlay file rather than a module name/version.
//   - It decides which grammar a dependency is read with: Normalize and ParseDep apply to names only, and a second answer elsewhere would let one string be a name in one place and a path in another.
//   - The extensions are IsOverlay's plus .sif.
func IsPathDep(value string) bool {
	value = strings.TrimSpace(value)
	return utils.IsOverlay(value) || utils.IsSif(value)
}
