package build

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/utils"
)

// InputOverride is the source a user named for one input: an http or https link, or the absolute path of a file.
type InputOverride struct {
	Name  string
	Value string
}

type overridesKey struct{}

// WithInputOverrides returns a context whose builds take these sources for the inputs they name.
func WithInputOverrides(ctx context.Context, overrides []InputOverride) context.Context {
	if len(overrides) == 0 {
		return ctx
	}
	byName := make(map[string]string, len(overrides))
	for _, o := range overrides {
		byName[o.Name] = o.Value
	}
	return context.WithValue(ctx, overridesKey{}, byName)
}

// overridesOf is the source named for each input by name, or nil.
func overridesOf(ctx context.Context) map[string]string {
	byName, _ := ctx.Value(overridesKey{}).(map[string]string)
	return byName
}

// ParseInputOverride reads NAME=VALUE. VALUE is an http or https link, or a file that exists, made absolute.
//   - A refusal never holds VALUE: a link may carry a token.
func ParseInputOverride(arg string) (InputOverride, error) {
	name, value, ok := strings.Cut(arg, "=")
	if !ok || !utils.IsName(name) {
		return InputOverride{}, errors.New("an input is written NAME=VALUE, with NAME the input's name")
	}
	value, err := checkSource(name, value)
	if err != nil {
		return InputOverride{}, err
	}
	return InputOverride{Name: name, Value: value}, nil
}

// ParseInputOverrides reads every --input value. A name given twice is refused.
func ParseInputOverrides(args []string) ([]InputOverride, error) {
	var out []InputOverride
	for _, arg := range args {
		o, err := ParseInputOverride(arg)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(out, func(seen InputOverride) bool { return seen.Name == o.Name }) {
			return nil, fmt.Errorf("--input %s is given twice", o.Name)
		}
		out = append(out, o)
	}
	return out, nil
}

// checkSource returns value as it is fetched: a link as written, a file as an absolute path.
func checkSource(name, value string) (string, error) {
	value = strings.TrimSpace(value)
	if isLink(value) {
		return value, nil
	}
	if path, ok := localFile(value); ok {
		return path, nil
	}
	return "", fmt.Errorf("input %s needs an http or https download link, or the path of a file that exists", name)
}

// overrideLine matches a line a job reads for an override: an input name, then =.
var overrideLine = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*=`)

// IsOverrideLine reports whether a line of a job's standard input is an override and not an answer.
//   - An answer is a link, which has a colon before any equals sign, or an absolute path.
func IsOverrideLine(line string) bool { return overrideLine.MatchString(line) }

// OverrideLines is the NAME=VALUE line of each override, in name order.
func OverrideLines(overrides []InputOverride) []string {
	lines := make([]string, 0, len(overrides))
	for _, o := range overrides {
		lines = append(lines, o.Name+"="+o.Value)
	}
	sort.Strings(lines)
	return lines
}

// StdinInput is the --input value that reads override lines on standard input.
const StdinInput = "-"

// ReadOverrideLines reads the override lines that lead standard input, and leaves the answers after them.
func ReadOverrideLines(ctx context.Context) ([]InputOverride, error) {
	if !utils.IsStdinPiped() {
		return nil, errors.New("--input - reads NAME=VALUE lines from a pipe or a file")
	}
	lines, err := utils.ReadLeadingLines(ctx, IsOverrideLine)
	if err != nil {
		return nil, err
	}
	return ParseInputOverrides(lines)
}

// overridesFor are the overrides of ctx for the inputs this build declares, in name order.
func (b *BuildObject) overridesFor(ctx context.Context) []InputOverride {
	byName := overridesOf(ctx)
	if len(byName) == 0 {
		return nil
	}
	inputs, err := b.declaredInputs()
	if err != nil {
		return nil
	}
	var out []InputOverride
	for _, src := range inputs {
		if value, ok := byName[src.Name]; ok {
			out = append(out, InputOverride{Name: src.Name, Value: value})
		}
	}
	return out
}

// jobInput ends the command of a build's job: the overrides of its inputs, then its answers, on standard input.
func (b *BuildObject) jobInput(ctx context.Context) string {
	return JobInput(OverrideLines(b.overridesFor(ctx)), b.inputAnswers)
}

// CheckInputOverrides refuses an --input that no build of the plan can take, and warns of one that no build will use.
//   - A name no build declares is refused with the names that are declared.
//   - A name two builds declare is refused with both, since one value cannot be told to belong to either.
//   - A name whose builds are all installed is a warning: nothing is fetched.
//   - A refusal never holds the value.
func (bg *BuildGraph) CheckInputOverrides() error {
	overrides := overridesOf(bg.ctx)
	if len(overrides) == 0 {
		return nil
	}
	declaredBy := map[string][]*BuildObject{}
	for _, obj := range bg.order {
		inputs, err := obj.declaredInputs()
		if err != nil {
			continue
		}
		for _, src := range inputs {
			declaredBy[src.Name] = append(declaredBy[src.Name], obj)
		}
	}
	names := make([]string, 0, len(overrides))
	for name := range overrides {
		names = append(names, name)
	}
	sort.Strings(names)
	log := logging.FromContext(bg.ctx)
	for _, name := range names {
		builds := declaredBy[name]
		switch {
		case len(builds) == 0:
			return fmt.Errorf("--input %s: no build in this command has an input called %s%s", name, name, declaredList(declaredBy))
		case len(builds) > 1:
			return fmt.Errorf("--input %s: %s all declare it. Give each its own command", name, joinBuildNames(builds))
		case bg.installedAlready(builds[0]):
			log.Warn(fmt.Sprintf("--input %s was not used: %s is installed", name, builds[0].NameVersion()))
		}
	}
	return nil
}

func declaredList(declaredBy map[string][]*BuildObject) string {
	if len(declaredBy) == 0 {
		return ""
	}
	names := make([]string, 0, len(declaredBy))
	for name := range declaredBy {
		names = append(names, name)
	}
	sort.Strings(names)
	return ". The inputs are " + strings.Join(names, ", ")
}

func joinBuildNames(builds []*BuildObject) string {
	names := make([]string, len(builds))
	for i, b := range builds {
		names[i] = b.NameVersion()
	}
	return strings.Join(names, ", ")
}
