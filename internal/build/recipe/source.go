package recipe

import (
	"errors"
	"fmt"
	"net/url"
	"slices"

	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
)

// Source is one #SOURCE: declaration: a name the recipe body refers to as
// $CNT_BUILD_SRC_<name>, the machines its file is for, and where the file comes from.
//
// A link only the user holds — expiring, per-user, EULA-gated — is declared with
// a Prompt instead of a URL, and the tool asks for it. The answer is never recorded.
type Source struct {
	Name   string
	Arch   Arches
	URL    string
	Prompt string
	Line   int
}

// For reports whether the line applies on arch.
func (s Source) For(arch string) bool {
	return slices.Contains(s.Arch, ArchNoarch) || slices.Contains(s.Arch, Arch(arch))
}

// sourceLine is a #SOURCE: line as written.
type sourceLine struct {
	Name   string `part:",value"`
	Arch   Arches `part:"arch"`
	URL    string `part:"url"`
	Prompt string `part:"prompt"`
	Line   int    `part:",line"`
}

// ErrNoSourceForArch is returned when a source is declared per architecture and
// none of its lines is for the one asked about.
var ErrNoSourceForArch = errors.New("no #SOURCE: for this architecture")

// readSource checks one #SOURCE: line.
//   - The name becomes an environment variable, so it holds only what one can.
//   - arch= is required. A line has exactly one of url=, a download, and prompt=, a question put to the user.
//   - url= is an http or https link with a host, which the build can fetch. Its {name} tokens are filled before the fetch, so they parse as text here.
func readSource(line sourceLine) (Source, error) {
	fail := func(format string, args ...any) (Source, error) {
		return Source{}, notation.ErrorAt("#SOURCE", line.Line, format, args...)
	}
	switch {
	case !utils.IsName(line.Name):
		return fail("%w", utils.Accepting(fmt.Errorf("%q is not a source name", line.Name), ": letters, digits and underscores, starting with a letter"))
	case len(line.Arch) == 0:
		return fail("arch= is required: noarch, or amd64 and arm64")
	case line.URL != "" && line.Prompt != "":
		return fail("url= and prompt= are two ways to get one file; write one")
	case line.URL == "" && line.Prompt == "":
		return fail("url= or prompt= is required")
	case line.URL != "" && !isFetchable(line.URL):
		return fail("url=%s is not an http or https link with a host", line.URL)
	}
	return Source(line), nil
}

// isFetchable reports whether raw is an http or https URL with a host.
func isFetchable(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// deriveArch is where a recipe builds, from its #SOURCE: lines.
//   - Two lines of one name never share an architecture, and noarch is never beside another line of its name.
//   - It is the architectures every name has a line for, with noarch covering all.
//   - All lines noarch make the result noarch. No line at all builds anywhere.
func deriveArch(sources []Source) ([]Arch, error) {
	if len(sources) == 0 {
		return nil, nil
	}
	byName := map[string][]Source{}
	var names []string
	allNoarch := true
	for _, src := range sources {
		for _, other := range byName[src.Name] {
			if slices.Contains(src.Arch, ArchNoarch) || slices.Contains(other.Arch, ArchNoarch) || slices.ContainsFunc(src.Arch, func(a Arch) bool { return slices.Contains(other.Arch, a) }) {
				return nil, notation.ErrorAt("#SOURCE", src.Line, "%s is for one architecture twice, here and on line %d", src.Name, other.Line)
			}
		}
		if _, seen := byName[src.Name]; !seen {
			names = append(names, src.Name)
		}
		byName[src.Name] = append(byName[src.Name], src)
		allNoarch = allNoarch && slices.Equal(src.Arch, Arches{ArchNoarch})
	}
	if allNoarch {
		return []Arch{ArchNoarch}, nil
	}
	var out []Arch
	for _, arch := range []Arch{ArchAMD64, ArchARM64} {
		if !slices.ContainsFunc(names, func(name string) bool {
			return !slices.ContainsFunc(byName[name], func(s Source) bool { return s.For(string(arch)) })
		}) {
			out = append(out, arch)
		}
	}
	if len(out) == 0 {
		return nil, notation.ErrorAt("#SOURCE", 0, "no architecture has a line for every source name")
	}
	return out, nil
}

// SourcesFor returns the #SOURCE: lines that apply on arch, one per name, in
// declaration order. A name declared only for other architectures is an error.
func (r *Recipe) SourcesFor(arch string) ([]Source, error) {
	var out []Source
	for _, src := range r.Sources {
		if src.For(arch) {
			out = append(out, src)
		}
	}
	for _, src := range r.Sources {
		if !hasSourceName(out, src.Name) {
			return out, fmt.Errorf("%w: #SOURCE: %s has no line for %s", ErrNoSourceForArch, src.Name, arch)
		}
	}
	return out, nil
}

func hasSourceName(sources []Source, name string) bool {
	for _, src := range sources {
		if src.Name == name {
			return true
		}
	}
	return false
}

// Prompts returns every question a build on arch must put to the user: each
// asked #SOURCE: that applies on arch, in declaration order. The answers are
// consumed by the fetch and never reach the recipe.
func (r *Recipe) Prompts(arch string) []string {
	var out []string
	sources, _ := r.SourcesFor(arch)
	for _, src := range sources {
		if src.Prompt != "" {
			out = append(out, src.Prompt)
		}
	}
	return out
}
