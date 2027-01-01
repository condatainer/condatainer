package conda

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The two lists an image embeds, read from the environment that was actually
// installed rather than from a second solve.
const (
	ExplicitFileName    = "explicit.txt"
	EnvironmentFileName = "environment.yml"
)

const (
	// condaMarker starts the packages of Conda's own explicit list.
	condaMarker = "@EXPLICIT"
	// listMarker starts those of CondaTainer's list, which can have pip packages. Conda and Micromamba refuse the file.
	listMarker = "@CONDATAINER-EXPLICIT"
	// pipMark starts the line of a pip package in CondaTainer's list.
	pipMark = "pip "
)

var (
	// pipLine is the line of a pip package: its requirement, name @ link or name==version.
	pipLine = regexp.MustCompile(`^pip ([A-Za-z0-9][A-Za-z0-9._-]*(?:\[[^\]\s]*\])?(?: @ \S+|==[^\s;]+))$`)
	// pipChecksum is the SHA-256 in the link of a pip package, with the separator of what follows it.
	pipChecksum = regexp.MustCompile(`sha256=[0-9a-f]{64}&?`)
)

// explicitSpec is what an explicit spec lists.
type explicitSpec struct {
	conda []string // the link of each Conda package, #<sha256> after it when it is known
	pip   []string // the requirement of each pip package
}

// scanExplicit reads the packages after the marker, and returns the marker, or "" when there is none.
//   - Everything before the marker is generated commentary, and so is a comment line.
//   - Only CondaTainer's list has pip lines.
//   - The checksum after a Conda link is dropped.
func scanExplicit(raw []byte) (spec explicitSpec, marker string) {
	for line := range strings.Lines(string(raw)) {
		line = strings.TrimSpace(line)
		if marker == "" {
			if line == condaMarker || line == listMarker {
				marker = line
			}
			continue
		}
		if m := pipLine.FindStringSubmatch(line); m != nil && marker == listMarker {
			spec.pip = append(spec.pip, m[1])
			continue
		}
		link, _, _ := strings.Cut(line, "#")
		if link = strings.TrimSpace(link); link != "" {
			spec.conda = append(spec.conda, link)
		}
	}
	return spec, marker
}

// write lists the Conda links, then the pip packages, each part sorted and every line ending in LF.
//   - `sha256sum explicit.txt` reproduces the identity by hand.
func (s explicitSpec) write() []byte {
	slices.Sort(s.conda)
	slices.Sort(s.pip)
	var sb strings.Builder
	sb.WriteString(listMarker + "\n")
	for _, link := range s.conda {
		sb.WriteString(link)
		sb.WriteByte('\n')
	}
	for _, requirement := range s.pip {
		sb.WriteString(pipMark)
		sb.WriteString(requirement)
		sb.WriteByte('\n')
	}
	return []byte(sb.String())
}

// IsExplicit reports whether raw is an explicit spec, Conda's or CondaTainer's: it holds the marker line of one.
func IsExplicit(raw []byte) bool {
	_, marker := scanExplicit(raw)
	return marker != ""
}

// ForMicromamba returns the Conda packages of CondaTainer's list as Conda's own explicit list, checksums included.
//   - ok is false for any other file, which Micromamba reads as it is.
func ForMicromamba(raw []byte) (list []byte, ok bool) {
	if _, marker := scanExplicit(raw); marker != listMarker {
		return nil, false
	}
	var sb strings.Builder
	for line := range strings.Lines(string(raw)) {
		line = strings.TrimSpace(line)
		if line == listMarker {
			line = condaMarker
		}
		if !pipLine.MatchString(line) {
			sb.WriteString(line)
			sb.WriteByte('\n')
		}
	}
	return []byte(sb.String()), true
}

// ForExport returns the list that a person gets: Conda's own explicit list when every package is from Conda, and CondaTainer's list when pip has some.
func ForExport(raw []byte) []byte {
	if list, ok := ForMicromamba(raw); ok && len(PipRequirements(raw)) == 0 {
		return list
	}
	return raw
}

// PipRequirements returns what pip installs for an explicit spec, one requirement for each pip package it lists.
func PipRequirements(raw []byte) []string {
	spec, _ := scanExplicit(raw)
	return spec.pip
}

// ListsPip reports whether a Conda file, an explicit spec or a YAML file, has packages for pip.
func ListsPip(raw []byte) bool {
	return len(PipRequirements(raw)) > 0 || len(pipEntries(raw)) > 0
}

// pipEntries returns the pip list of a YAML environment file, as pip gets it.
func pipEntries(raw []byte) []string {
	var doc struct {
		Dependencies []any `yaml:"dependencies"`
	}
	if yaml.Unmarshal(raw, &doc) != nil {
		return nil
	}
	var entries []string
	for _, dependency := range doc.Dependencies {
		group, _ := dependency.(map[string]any)
		list, _ := group["pip"].([]any)
		for _, entry := range list {
			entries = append(entries, strings.TrimSpace(fmt.Sprint(entry)))
		}
	}
	return entries
}

// WithoutChecksums returns an explicit spec without the checksum of any package. A Git commit stays, since it is part of the address.
func WithoutChecksums(raw []byte) []byte {
	spec, _ := scanExplicit(raw)
	for i, requirement := range spec.pip {
		spec.pip[i] = strings.TrimSuffix(pipChecksum.ReplaceAllString(requirement, ""), "#")
	}
	return spec.write()
}

// errNoPackages reports a package set with nothing in it, which no list can describe.
var errNoPackages = errors.New("conda: no packages")

// Explicit writes the canonical explicit.txt of in.
//   - It is the one writer of that file, for a solve and for an installed environment, since the identity hashes these bytes.
func (in Installed) Explicit() ([]byte, error) {
	if len(in.Packages) == 0 {
		return nil, errNoPackages
	}
	var spec explicitSpec
	for _, pkg := range in.Packages {
		link := withoutLogin(strings.TrimSpace(pkg.URL))
		if link == "" {
			return nil, fmt.Errorf("conda: %s has no URL, so no explicit spec can be written", pkg.Name)
		}
		if isSHA256(pkg.SHA256) {
			link += "#" + pkg.SHA256
		}
		spec.conda = append(spec.conda, link)
	}
	for _, p := range in.Pip {
		spec.pip = append(spec.pip, p.Requirement())
	}
	return spec.write(), nil
}

// EnvironmentOptions says what an environment.yml shows of each package. An image embeds the one of the zero value.
type EnvironmentOptions struct {
	Builds  bool     // the build string
	Subdirs bool     // the channel and platform in front
	Specs   []string // these in place of every Conda package
}

// Environment writes the environment.yml of in: channels in priority order, dependencies sorted, no name and no prefix.
//   - Channels are kept. Without them `micromamba create -f` resolves against whatever the next machine has configured, which is not a rebuild.
//   - The channels are those of the packages, never the configuration's. priority supplies only the order.
//   - A channel absent from priority is appended after the known ones, sorted. Adding an unused channel to a site's config changes no key.
func (in Installed) Environment(priority []string, opts EnvironmentOptions) ([]byte, error) {
	if len(in.Packages) == 0 {
		return nil, errNoPackages
	}
	deps := slices.Clone(opts.Specs)
	for _, pkg := range in.Packages {
		if pkg.Name == "" || pkg.Version == "" {
			return nil, fmt.Errorf("conda: a package is missing its name or version")
		}
		if opts.Specs != nil {
			continue
		}
		dep := pkg.Name + "=" + pkg.Version
		if opts.Builds {
			dep += "=" + pkg.Build
		}
		if opts.Subdirs {
			dep = channelName(pkg.Channel) + "/" + pkg.Subdir + "::" + dep
		}
		deps = append(deps, dep)
	}
	var pip []string
	for _, p := range in.Pip {
		pip = append(pip, p.dependency())
	}
	slices.Sort(deps)
	slices.Sort(pip)

	known := make([]string, len(priority))
	for i, ch := range priority {
		known[i] = channelName(ch)
	}
	var sb strings.Builder
	sb.WriteString("channels:\n")
	for _, ch := range OrderChannels(in.Channels(), known) {
		fmt.Fprintf(&sb, "  - %s\n", ch)
	}
	sb.WriteString("dependencies:\n")
	for _, d := range deps {
		fmt.Fprintf(&sb, "  - %s\n", d)
	}
	if len(pip) > 0 {
		sb.WriteString("  - pip:\n")
		for _, p := range pip {
			fmt.Fprintf(&sb, "      - %s\n", p)
		}
	}
	return []byte(sb.String()), nil
}

// Channels returns the channels that the packages came from, sorted.
func (in Installed) Channels() []string {
	var channels []string
	for _, pkg := range in.Packages {
		if channel := channelName(pkg.Channel); channel != "" {
			channels = append(channels, channel)
		}
	}
	slices.Sort(channels)
	return slices.Compact(channels)
}

// OrderChannels returns the exported channels in the configured priority order.
//   - Only channels present in exported survive: those are the ones that provided a package.
//   - Anything configured but unused is left out, and anything used but unconfigured — a mirror, or a `bioconda::star` annotation — is appended after the known ones, sorted, rather than dropped.
func OrderChannels(exported, priority []string) []string {
	present := make(map[string]bool, len(exported))
	for _, ch := range exported {
		if ch = strings.TrimSpace(ch); ch != "" {
			present[ch] = true
		}
	}

	out := make([]string, 0, len(present))
	for _, ch := range priority {
		if present[ch] {
			out = append(out, ch)
			delete(present, ch)
		}
	}
	rest := make([]string, 0, len(present))
	for ch := range present {
		rest = append(rest, ch)
	}
	slices.Sort(rest)
	return append(out, rest...)
}

// Package is one Conda package, as `micromamba create --dry-run --json` and the
// files of conda-meta describe it.
type Package struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Build   string `json:"build_string"`
	URL     string `json:"url"`
	Channel string `json:"channel"`
	Subdir  string `json:"subdir"`
	SHA256  string `json:"sha256"`
}

// DryRun is the subset of `micromamba create --dry-run --json` that describes
// what would be installed.
type DryRun struct {
	Actions struct {
		Fetch []Package `json:"FETCH"`
		Link  []Package `json:"LINK"`
	} `json:"actions"`
}

// Resolved returns the packages a dry run would install, preferring LINK — the
// set that ends up in the environment — and falling back to FETCH, which is only
// what has to be downloaded and so omits anything already in the package cache.
func (d DryRun) Resolved() []Package {
	if len(d.Actions.Link) > 0 {
		return d.Actions.Link
	}
	return d.Actions.Fetch
}

// condaHosts are the sites whose channels are named without the site.
var condaHosts = []string{"https://conda.anaconda.org/", "https://repo.anaconda.com/"}

// channelName is a channel as a list names it, without a login, whether it was written as a name or a link.
//   - A channel of another site keeps its link, which is the only way to reach it.
//   - conda-forge/linux-64 and conda-forge/noarch are one channel, so the platform is dropped.
func channelName(channel string) string {
	channel = withoutLogin(strings.TrimSuffix(strings.TrimSpace(channel), "/") + "/")
	for _, host := range condaHosts {
		channel = strings.TrimPrefix(channel, host)
	}
	channel = strings.Trim(channel, "/")
	return condaSubdir.ReplaceAllString(channel, "")
}

// condaSubdir is the platform at the end of a channel's link.
var condaSubdir = regexp.MustCompile(`/(?:noarch|(?:linux|osx|win|freebsd|emscripten|wasi)-[a-z0-9_]+)$`)
