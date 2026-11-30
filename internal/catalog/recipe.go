package catalog

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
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
	Axes           map[string][]AxisLine `json:"ph,omitempty"`  // the #PH: lines as written, by axis
	EnvNames       []string              `json:"env,omitempty"` // the variables the #ENV: lines export, in order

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

// archesOffering lists the other architectures whose #PH: lists give name, for a template whose lists for arch do not.
func (e *Entry) archesOffering(name, arch string) []Arch {
	var out []Arch
	for _, other := range e.axisArches() {
		if string(other) == arch {
			continue
		}
		if _, ok := NewTemplate(e.TargetTemplate).Match(name, e.ForArch(string(other)).PH); ok {
			out = append(out, other)
		}
	}
	return out
}

// Recipe is an Entry plus everything only reading the file can tell.
type Recipe struct {
	Entry
	Env        []EnvVar
	Sources    []SourceURL // #SOURCE: declarations, in order
	Tests      []string    // #TEST: commands, in order, with their shell quoting as written
	Directives []string    // #SBATCH / #PBS / #BSUB, verbatim
	// License is #LICENSE: as written — an SPDX expression, kept verbatim and
	// never parsed. Deriving redistribution permission from a licence
	// expression is a judgement a tool gets wrong in the permissive direction,
	// and that direction cannot be taken back, so this documents and decides
	// nothing. Redistribute is the decision.
	License string
	// Redistribute is #REDISTRIBUTE: lower-cased, "" when the recipe did not
	// answer. The reader refuses anything but yes or no; Redistributable reads it
	// as the tri-state the answer actually is.
	Redistribute string
	// DeclaredType is #TYPE: lower-cased and verbatim, "" when the recipe did
	// not declare one. Type holds what DeriveType made of it, which for anything
	// but app or data is the default from the name and file format, so this is
	// kept for the reader to refuse the declaration rather than let it read as silence.
	DeclaredType string
	// Text is the recipe as fetched, tokens and all. It is what an artifact
	// embeds and what a rebuild starts from.
	Text []byte
	// Rendered is Text with a template's placeholders substituted — what the
	// build runs. Empty for a recipe that is not a template.
	Rendered []byte
}

// Redistributable reports the recipe's #REDISTRIBUTE: answer, or nil when it did not answer.
//   - Three states, not two: an absent declaration is a different fact from a considered "no" and defaults by the artifact's type.
//   - A caller that flattens nil to false refuses everything nobody has annotated yet.
func (r *Recipe) Redistributable() *bool {
	switch r.Redistribute {
	case "yes":
		yes := true
		return &yes
	case "no":
		no := false
		return &no
	}
	return nil
}

// Script returns the bytes to execute: the rendered copy for an expanded
// template, the recipe itself otherwise.
func (r *Recipe) Script() []byte {
	if len(r.Rendered) > 0 {
		return r.Rendered
	}
	return r.Text
}

// Arch is one architecture a #SOURCE: file is for.
//   - amd64 and arm64 name an architecture the recipe may be built on.
//   - noarch declares the file the same on every machine. Nothing can work that out by inspection, so portability must be declared.
type Arch string

const (
	ArchAMD64  Arch = "amd64"
	ArchARM64  Arch = "arm64"
	ArchNoarch Arch = "noarch"
)

// Noarch reports whether the recipe declares its result portable.
func (e *Entry) Noarch() bool { return slices.Contains(e.Arch, ArchNoarch) }

// BuildableOn reports whether the recipe may be built on arch.
//   - A recipe with no #SOURCE: builds anywhere, and so does a noarch one.
//   - A list names the architectures it builds on.
func (e *Entry) BuildableOn(arch string) error {
	if len(e.Arch) == 0 || e.Noarch() || slices.Contains(e.Arch, Arch(arch)) {
		return nil
	}
	return fmt.Errorf("%w: %s builds on %s only; this machine is %s",
		ErrUnsupportedArch, e.Name, joinArch(e.Arch), arch)
}

func joinArch(archs []Arch) string {
	names := make([]string, len(archs))
	for i, a := range archs {
		names[i] = string(a)
	}
	return strings.Join(names, " and ")
}

// EnvVar is one #ENV: contribution. Segments keep {prefix} intact, since the
// mount path is not known until the artifact is loaded.
type EnvVar struct {
	Key      string
	Segments []Segment
	Note     string // desc=: what the variable holds, tokens and all
}

// Segment is a run of literal text, or a {token} when IsToken.
type Segment struct {
	Text    string
	IsToken bool
}

// Value renders the segments with tokens substituted from vars. A token with no
// entry is left in braces, which is how {prefix} survives to the manifest.
func (e EnvVar) Value(vars map[string]string) string {
	var b strings.Builder
	for _, s := range e.Segments {
		switch v, ok := vars[s.Text]; {
		case !s.IsToken:
			b.WriteString(s.Text)
		case ok:
			b.WriteString(v)
		default:
			b.WriteByte('{')
			b.WriteString(s.Text)
			b.WriteByte('}')
		}
	}
	return b.String()
}

// isTemplateTarget reports whether a #TARGET: makes a template: it has a {token}. A target with none, as orad/2.7.0, names one module.
func isTemplateTarget(target string) bool {
	return placeholderToken.MatchString(target)
}

// recipeKey is the index key of the recipe at path: the path under recipes/, without .def.
func recipeKey(path string) string {
	return strings.TrimPrefix(strings.TrimSuffix(path, ".def"), recipesDir+"/")
}

// ParseRecipe reads a recipe's headers and body. path is relative to the source
// root and carries what the file cannot: the module name, and whether it is a
// .def. A leading recipes/ is optional, so an index path and a bare module path
// both work.
func ParseRecipe(path string, r io.Reader) (*Recipe, error) {
	text, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}

	isDef := strings.HasSuffix(path, ".def")
	rec := &Recipe{Text: text}
	rec.Path = path
	rec.Name = recipeKey(path)

	var h buildHeader
	notation.WarnStray(path, notation.Stray(text, buildKeys...))
	rec.Directives = scanDirectives(text)
	if err := notation.DecodeHeader(text, &h, passedRecipeKeys...); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalidRecipe, path, err)
	}
	if err := rec.readHeader(h); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalidRecipe, path, err)
	}

	if rec.Arch, err = deriveArch(rec.Sources); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalidRecipe, path, err)
	}
	if err := rec.phArch(); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalidRecipe, path, err)
	}
	rec.IsTemplate = isTemplateTarget(rec.TargetTemplate)
	for _, env := range rec.Env {
		rec.EnvNames = append(rec.EnvNames, env.Key)
	}
	rec.Type = DeriveType(rec.Name, rec.TargetTemplate, isDef, rec.DeclaredType)
	if rec.Type != DeriveType(rec.Name, rec.TargetTemplate, isDef, "") {
		rec.TypeOverride = rec.Type
	}
	if problems := rec.problems(isDef); len(problems) > 0 {
		return nil, fmt.Errorf("%w: %s: %s", ErrInvalidRecipe, path, strings.Join(problems, "; "))
	}
	return rec, nil
}

// buildHeader is every header a build recipe reads, one field for each key.
type buildHeader struct {
	Type         string       `key:"#TYPE"`
	Desc         string       `key:"#DESC"`
	URL          string       `key:"#URL"`
	License      string       `key:"#LICENSE"`
	Redistribute string       `key:"#REDISTRIBUTE"`
	Target       string       `key:"#TARGET"`
	Deps         []recipeDep  `key:"#DEP"`
	Env          []envLine    `key:"#ENV"`
	Sources      []sourceLine `key:"#SOURCE"`
	PH           []phAxis     `key:"#PH"`
	Tests        []testLine   `key:"#TEST"`
}

// buildKeys are the headers a build recipe reads. One after the header block is reported, not dropped silently.
var buildKeys = notation.Keys(buildHeader{})

// passedRecipeKeys are the headers a build recipe carries for another reader, which ParseRecipe passes over.
//   - The scheduler reads the resource headers from the same file in its own pass.
//   - cnt's updater reads #AUTOUPDATE:, and nothing in this client does.
//   - Any other header is refused, so a typo or a header of another kind of file is never dropped silently.
var passedRecipeKeys = []string{"#NCPU", "#MEM", "#TIME", "#GPU", "#AUTOUPDATE"}

// readHeader checks each decoded line by its own rules and records it, reporting every problem.
func (rec *Recipe) readHeader(h buildHeader) error {
	rec.DeclaredType = strings.ToLower(strings.TrimSpace(h.Type))
	rec.Description, rec.URL, rec.License, rec.TargetTemplate = h.Desc, h.URL, h.License, h.Target
	rec.Redistribute = strings.ToLower(strings.TrimSpace(h.Redistribute))

	var errs []error
	for _, line := range h.Deps {
		dep, err := readDep(line)
		errs = append(errs, err)
		if err == nil {
			rec.Deps = append(rec.Deps, dep.String())
		}
	}
	envLines := map[string]int{}
	for _, line := range h.Env {
		env, err := readEnv(line, envLines)
		errs = append(errs, err)
		if err == nil {
			rec.Env = append(rec.Env, env)
		}
	}
	for _, line := range h.Sources {
		src, err := readSource(line)
		errs = append(errs, err)
		if err == nil {
			rec.Sources = append(rec.Sources, src)
		}
	}
	for _, axis := range h.PH {
		errs = append(errs, rec.readPH(axis))
	}
	for _, test := range h.Tests {
		if cmd := strings.TrimSpace(test.Cmd); cmd != "" {
			rec.Tests = append(rec.Tests, cmd)
		} else {
			errs = append(errs, notation.ErrorAt("#TEST", test.Line, "a test command is required"))
		}
	}
	return errors.Join(errs...)
}

// testLine is a #TEST: line: one shell command, with its quoting as written.
type testLine struct {
	Cmd  string `part:",text"`
	Line int    `part:",line"`
}

// recipeDep is a build recipe's #DEP: line: a module name, and min= for the lowest version it admits.
type recipeDep struct {
	Name utils.Module  `part:",value"`
	Min  utils.Version `part:"min"`
	Line int           `part:",line"`
}

// readDep checks one #DEP: line and returns the dependency it names.
func readDep(line recipeDep) (utils.Dep, error) {
	dep, err := utils.ParseDep(string(line.Name))
	if err != nil {
		return utils.Dep{}, notation.ErrorAt("#DEP", line.Line, "%w", err)
	}
	dep.Min = string(line.Min)
	return dep, nil
}

// phAxis is a #PH: line: one axis of a template's name, the values it takes, and the machines the list is for.
type phAxis struct {
	Name    string          `part:",value"`
	Values  notation.Values `part:"values"`
	Default string          `part:"default"`
	Arch    Arches          `part:"arch"`
	Sort    notation.Sort   `part:"sort"`
	Line    int             `part:",line"`
}

// readPH checks one #PH: line and adds it to Axes.
//   - The name is a token name, and not the reserved prefix.
//   - values= is required. Each value follows the character rule of a name's part, since it fills a token.
//   - default= is one of the values.
//   - arch= is amd64 and arm64. An axis repeats only for other architectures, so two of its lines never share one, and a line without arch= stands alone.
//   - sort= is kept and its order is not checked, since order changes nothing that is built or resolved.
func (rec *Recipe) readPH(axis phAxis) error {
	fail := func(format string, args ...any) error { return notation.ErrorAt("#PH", axis.Line, format, args...) }
	switch {
	case !utils.IsTokenName(axis.Name):
		return fail("%q is not an axis name: lower-case letters, digits and underscores", axis.Name)
	case axis.Name == reservedPH:
		return fail("{%s} is filled when the image is loaded, not at build time", reservedPH)
	case len(axis.Values.Entries) == 0:
		return fail("values= is required")
	case axis.Default != "" && !slices.Contains(axis.Values.Entries, axis.Default):
		return fail("default=%s is not one of the values", axis.Default)
	case slices.Contains(axis.Arch, ArchNoarch):
		return fail("arch= is amd64 and arm64; a list for every machine is written without arch=")
	}
	for _, other := range rec.Axes[axis.Name] {
		switch {
		case len(other.Arch) == 0 && len(axis.Arch) == 0:
			return fail("%s is declared on line %d too", axis.Name, other.Line)
		case len(other.Arch) == 0 || len(axis.Arch) == 0:
			return fail("%s is declared on line %d too; a line without arch= is for every machine, so it stands alone", axis.Name, other.Line)
		}
		for _, arch := range axis.Arch {
			if slices.Contains(other.Arch, arch) {
				return fail("%s is declared for %s on line %d too", axis.Name, arch, other.Line)
			}
		}
	}
	for _, v := range axis.Values.Entries {
		if err := utils.CheckPart(v); err != nil {
			return fail("values=: %w", err)
		}
	}
	values := axis.Values.Entries
	if axis.Values.Open {
		values = append(values, "*")
	}
	if rec.Axes == nil {
		rec.Axes = map[string][]AxisLine{}
	}
	rec.Axes[axis.Name] = append(rec.Axes[axis.Name], AxisLine{Arch: axis.Arch, Values: values, Default: axis.Default, Sort: axis.Sort, Line: axis.Line})
	return nil
}

// phArch checks the #PH: lines written with arch= against where the recipe builds.
//   - arch= on #PH: says which machines can build each version, and says nothing about the content.
//   - With #SOURCE: lines, those decide where it builds, and each #PH: architecture is one they build for. A noarch recipe builds on every machine.
//   - Without, the #PH: lines decide: the recipe builds on every architecture they name.
//   - An axis written with arch= has a line for every architecture the recipe builds for.
func (rec *Recipe) phArch() error {
	basis := "the #SOURCE: lines build for"
	if named := rec.axisArches(); len(rec.Sources) == 0 && len(named) > 0 {
		rec.Arch = named
		basis = "another #PH: line is written for"
	}
	builds := rec.Arch
	if rec.Noarch() {
		builds = []Arch{ArchAMD64, ArchARM64}
	}
	for _, name := range slices.Sorted(maps.Keys(rec.Axes)) {
		lines := rec.Axes[name]
		if len(lines[0].Arch) == 0 {
			continue
		}
		for _, line := range lines {
			for _, arch := range line.Arch {
				if !slices.Contains(builds, arch) {
					return fmt.Errorf("#PH: %s on line %d is for %s, and no #SOURCE: line builds for it", name, line.Line, arch)
				}
			}
		}
		for _, arch := range builds {
			if !slices.ContainsFunc(lines, func(l AxisLine) bool { return l.For(string(arch)) }) {
				return fmt.Errorf("#PH: %s has no line for %s, which %s", name, arch, basis)
			}
		}
	}
	return nil
}

// placeholderProblems checks #TARGET: and #PH: against each other, once for every machine's lists.
func placeholderProblems(rec *Recipe) []string {
	arches := []string{""}
	if named := rec.axisArches(); len(named) > 0 {
		arches = nil
		for _, arch := range named {
			arches = append(arches, string(arch))
		}
	}
	var out []string
	for _, arch := range arches {
		ph := rec.Entry.ForArch(arch).PH
		for _, problem := range ValidateTemplate(rec.TargetTemplate, ph) {
			if !slices.Contains(out, problem) {
				out = append(out, problem)
			}
		}
	}
	return out
}

// scanDirectives returns every scheduler directive line of the header block, verbatim.
//   - These are not annotations: `#SBATCH --time=01:00:00` has no `#KEY: value` shape, and cutting it on the first colon would split the value.
//   - They are matched by prefix and handed to the scheduler packages to parse.
func scanDirectives(text []byte) []string {
	var out []string
	lines := strings.Split(string(text), "\n")
	for _, line := range lines[:utils.HeaderEnd(lines)] {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		switch {
		case strings.HasPrefix(line, "#SBATCH"),
			strings.HasPrefix(line, "#PBS"),
			strings.HasPrefix(line, "#BSUB"):
			out = append(out, line)
		}
	}
	return out
}

// SourceURL is one #SOURCE: declaration: a name the recipe body refers to as
// $CNT_BUILD_SRC_<name>, the machines its file is for, and where the file comes from.
//
// A link only the user holds — expiring, per-user, EULA-gated — is declared with
// a Prompt instead of a URL, and the tool asks for it. The answer is never recorded.
type SourceURL struct {
	Name   string
	Arch   Arches
	URL    string
	Prompt string
	Line   int
}

// For reports whether the line applies on arch.
func (s SourceURL) For(arch string) bool {
	return slices.Contains(s.Arch, ArchNoarch) || slices.Contains(s.Arch, Arch(arch))
}

// Arches is the arch= list of a #SOURCE: line: amd64 and arm64, each at most once, or noarch alone.
type Arches []Arch

func (a *Arches) UnmarshalText(text []byte) error {
	var out Arches
	for _, word := range strings.Split(string(text), ",") {
		arch := Arch(word)
		switch {
		case arch != ArchAMD64 && arch != ArchARM64 && arch != ArchNoarch:
			return fmt.Errorf("%q is not an architecture; the values are noarch, or amd64 and arm64", word)
		case slices.Contains(out, arch):
			return fmt.Errorf("%s is listed twice", arch)
		}
		out = append(out, arch)
	}
	if slices.Contains(out, ArchNoarch) && len(out) > 1 {
		return errors.New("noarch is the same file everywhere, so it is listed alone")
	}
	*a = out
	return nil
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
func readSource(line sourceLine) (SourceURL, error) {
	fail := func(format string, args ...any) (SourceURL, error) {
		return SourceURL{}, notation.ErrorAt("#SOURCE", line.Line, format, args...)
	}
	switch {
	case !isVariableName(line.Name):
		return fail("%q is not a source name: letters, digits and underscores, not starting with a digit", line.Name)
	case len(line.Arch) == 0:
		return fail("arch= is required: noarch, or amd64 and arm64")
	case line.URL != "" && line.Prompt != "":
		return fail("url= and prompt= are two ways to get one file; write one")
	case line.URL == "" && line.Prompt == "":
		return fail("url= or prompt= is required")
	case line.URL != "" && !isFetchable(line.URL):
		return fail("url=%s is not an http or https link with a host", line.URL)
	}
	return SourceURL(line), nil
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
func deriveArch(sources []SourceURL) ([]Arch, error) {
	if len(sources) == 0 {
		return nil, nil
	}
	byName := map[string][]SourceURL{}
	var names []string
	allNoarch := true
	for _, src := range sources {
		for _, other := range byName[src.Name] {
			if slices.Contains(src.Arch, ArchNoarch) || slices.Contains(other.Arch, ArchNoarch) || slices.ContainsFunc(src.Arch, func(a Arch) bool { return slices.Contains(other.Arch, a) }) {
				return nil, fmt.Errorf("#SOURCE: %s on lines %d and %d is for one architecture twice", src.Name, other.Line, src.Line)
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
			return !slices.ContainsFunc(byName[name], func(s SourceURL) bool { return s.For(string(arch)) })
		}) {
			out = append(out, arch)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("#SOURCE: no architecture has a line for every source name")
	}
	return out, nil
}

// SourcesFor returns the #SOURCE: lines that apply on arch, one per name, in
// declaration order. A name declared only for other architectures is an error.
func (r *Recipe) SourcesFor(arch string) ([]SourceURL, error) {
	var out []SourceURL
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

func hasSourceName(sources []SourceURL, name string) bool {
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

// isVariableName reports whether name can be an environment variable, or the tail of one such as $CNT_BUILD_SRC_<name>.
func isVariableName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
		default:
			return false
		}
	}
	return name[0] < '0' || name[0] > '9'
}

// envLine is an #ENV: line: the variable, value= for what it is set to, and desc= for what it holds.
type envLine struct {
	Name  string `part:",value"`
	Value string `part:"value"`
	Desc  string `part:"desc"`
	Line  int    `part:",line"`
}

// readEnv checks one #ENV: line. lines holds the line of each name read so far.
//   - The name is a variable name, and a name set twice is refused, naming both lines.
//   - value= is required. It keeps its {name} tokens, and {prefix} stays until the image is loaded.
func readEnv(line envLine, lines map[string]int) (EnvVar, error) {
	fail := func(format string, args ...any) (EnvVar, error) {
		return EnvVar{}, notation.ErrorAt("#ENV", line.Line, format, args...)
	}
	switch {
	case !isVariableName(line.Name):
		return fail("%q is not a variable name: letters, digits and underscores, not starting with a digit", line.Name)
	case line.Value == "":
		return fail("value= is required")
	}
	if first, dup := lines[line.Name]; dup {
		return fail("%s is set on line %d too", line.Name, first)
	}
	lines[line.Name] = line.Line
	return EnvVar{Key: line.Name, Segments: tokenize(line.Value), Note: line.Desc}, nil
}

// tokenize splits text into literal runs and {token} runs.
func tokenize(text string) []Segment {
	var out []Segment
	for text != "" {
		open := strings.IndexByte(text, '{')
		if open < 0 {
			return append(out, Segment{Text: text})
		}
		close := strings.IndexByte(text[open:], '}')
		if close < 0 {
			return append(out, Segment{Text: text})
		}
		close += open
		if open > 0 {
			out = append(out, Segment{Text: text[:open]})
		}
		out = append(out, Segment{Text: text[open+1 : close], IsToken: true})
		text = text[close+1:]
	}
	return out
}
