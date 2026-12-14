package recipe

import (
	"errors"
	"fmt"
	"net/url"
	"slices"

	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
)

// Input is one #INPUT: declaration: a name the recipe body refers to as
// $CNT_BUILD_INPUT_<name>, the machines its file is for, and where the file comes from.
//
// A link only the user holds — expiring, per-user, EULA-gated — is declared with
// a Prompt instead of a URL, and the tool asks for it. The answer is never recorded.
type Input struct {
	Name   string
	Arch   Arches
	URL    string
	Prompt string
	Line   int
}

// For reports whether the line applies on arch.
func (s Input) For(arch string) bool {
	return slices.Contains(s.Arch, ArchNoarch) || slices.Contains(s.Arch, Arch(arch))
}

// inputLine is a #INPUT: line as written.
type inputLine struct {
	Name   string `part:",value" doc:"the input name: letters, digits and underscores, starting with a letter"`
	Arch   Arches `part:"arch" doc:"Required. The machines the file is for: 'noarch', or 'amd64' and 'arm64'."`
	URL    string `part:"url" doc:"An 'http' or 'https' link to the file. A line has one of 'url=' and 'prompt='."`
	Prompt string `part:"prompt" doc:"A question that asks for a link or a file path when the build starts."`
	Line   int    `part:",line"`
}

// ErrNoInputForArch is returned when an input is declared per architecture and
// none of its lines is for the one asked about.
var ErrNoInputForArch = errors.New("no #INPUT: for this architecture")

// readInput checks one #INPUT: line.
//   - The name becomes an environment variable, so it holds only what one can.
//   - arch= is required. A line has exactly one of url=, a download, and prompt=, a question put to the user.
//   - url= is an http or https link with a host, which the build can fetch. Its {{name}} tokens are filled before the fetch, so they parse as text here.
func readInput(line inputLine) (Input, error) {
	fail := func(format string, args ...any) (Input, error) {
		return Input{}, notation.ErrorAt("#INPUT", line.Line, format, args...)
	}
	switch {
	case !utils.IsName(line.Name):
		return fail("%w", utils.Accepting(fmt.Errorf("%q is not an input name", line.Name), ": letters, digits and underscores, starting with a letter"))
	case len(line.Arch) == 0:
		return fail("arch= is required: noarch, or amd64 and arm64")
	case line.URL != "" && line.Prompt != "":
		return fail("url= and prompt= are two ways to get one file; write one")
	case line.URL == "" && line.Prompt == "":
		return fail("url= or prompt= is required")
	case line.URL != "" && !isFetchable(line.URL):
		return fail("url=%s is not an http or https link with a host", line.URL)
	}
	return Input(line), nil
}

// isFetchable reports whether raw is an http or https URL with a host.
func isFetchable(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// deriveArch is where a recipe builds, from its #INPUT: lines.
//   - Two lines of one name never share an architecture, and noarch is never beside another line of its name.
//   - It is the architectures every name has a line for, with noarch covering all.
//   - All lines noarch make the result noarch. No line at all builds anywhere.
func deriveArch(inputs []Input) ([]Arch, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	byName := map[string][]Input{}
	var names []string
	allNoarch := true
	for _, src := range inputs {
		for _, other := range byName[src.Name] {
			if slices.Contains(src.Arch, ArchNoarch) || slices.Contains(other.Arch, ArchNoarch) || slices.ContainsFunc(src.Arch, func(a Arch) bool { return slices.Contains(other.Arch, a) }) {
				return nil, notation.ErrorAt("#INPUT", src.Line, "%s is for one architecture twice, here and on line %d", src.Name, other.Line)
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
			return !slices.ContainsFunc(byName[name], func(s Input) bool { return s.For(string(arch)) })
		}) {
			out = append(out, arch)
		}
	}
	if len(out) == 0 {
		return nil, notation.ErrorAt("#INPUT", 0, "no architecture has a line for every input name")
	}
	return out, nil
}

// InputsFor returns the #INPUT: lines that apply on arch, one per name, in
// declaration order. A name declared only for other architectures is an error.
func (r *Recipe) InputsFor(arch string) ([]Input, error) {
	var out []Input
	for _, src := range r.Inputs {
		if src.For(arch) {
			out = append(out, src)
		}
	}
	for _, src := range r.Inputs {
		if !hasInputName(out, src.Name) {
			return out, fmt.Errorf("%w: #INPUT: %s has no line for %s", ErrNoInputForArch, src.Name, arch)
		}
	}
	return out, nil
}

func hasInputName(inputs []Input, name string) bool {
	for _, src := range inputs {
		if src.Name == name {
			return true
		}
	}
	return false
}

// Asked is an asked #INPUT: that applies on an architecture: the input's name and its question.
type Asked struct {
	Name   string
	Prompt string
}

// Asked returns every asked #INPUT: that applies on arch, in declaration order.
func (r *Recipe) Asked(arch string) []Asked {
	var out []Asked
	inputs, _ := r.InputsFor(arch)
	for _, src := range inputs {
		if src.Prompt != "" {
			out = append(out, Asked{Name: src.Name, Prompt: src.Prompt})
		}
	}
	return out
}

// Prompts returns every question a build on arch must put to the user: each
// asked #INPUT: that applies on arch, in declaration order. The answers are
// consumed by the fetch and never reach the recipe.
func (r *Recipe) Prompts(arch string) []string {
	var out []string
	for _, asked := range r.Asked(arch) {
		out = append(out, asked.Prompt)
	}
	return out
}
