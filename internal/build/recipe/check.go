package recipe

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
)

// ErrNoBuildPrefix reports a script that never reads $CNT_BUILD_PREFIX, so a build would write no files.
var ErrNoBuildPrefix = errors.New("the script never reads $CNT_BUILD_PREFIX, where a build writes its files; read it, or pass it to the script that installs")

// CheckBuildable refuses a script recipe that never reads $CNT_BUILD_PREFIX.
//   - It is for a recipe about to be built. The embedded recipe of an artifact already built is read without it, since that build wrote its files.
func (rec *Recipe) CheckBuildable() error {
	if strings.HasSuffix(rec.Path, ".def") || utils.ExpandsBuildPrefix(rec.Text) {
		return nil
	}
	return ErrNoBuildPrefix
}

// problems reports the rules the recipe breaks across its lines, after every line has read.
//   - axesRead is false when a #PH: or #TARGET: line did not read, and then nothing is checked against them.
//   - varsRead is false when a #VAR: line did not read, and then the vars and the tokens are not checked.
//   - They are checked when the file is read, so a recipe that breaks one is skipped by a directory source and never reaches a build.
//   - The #TARGET: of a template follows the character rule of a name, #TARGET: and #PH: agree, and every {{name}} in a header is a #PH: axis or a #VAR:. A single-brace {name} is refused.
//   - A definition declares #INPUT: only with a %post, which is what reads the file.
//   - A definition declares no #TEST:. Apptainer builds it from its own bootstrap, so nothing would run one.
//   - #TYPE: agrees with the type, and #REDISTRIBUTE: is yes or no. A typo read as silence would build or publish what the author did not mean.
func (rec *Recipe) problems(isDef, axesRead, varsRead bool) []error {
	var out []error
	if axesRead {
		if rec.IsTemplate {
			if err := module.CheckName(rec.TargetTemplate, true); err != nil {
				out = append(out, notation.ErrorAt("#TARGET", lineOf(rec.Text, "#TARGET"), "%s: %w", rec.TargetTemplate, err))
			}
		}
		axes := slices.Collect(maps.Keys(rec.Axes))
		slices.Sort(axes)
		out = append(out, placeholderProblems(rec)...)
		if varsRead {
			out = append(out, varProblems(rec)...)
			out = append(out, tokenProblems(rec.Text, axes, rec.varNames())...)
		}
	}
	add := func(key, format string, args ...any) {
		out = append(out, notation.ErrorAt(key, lineOf(rec.Text, key), format, args...))
	}

	if isDef {
		if len(rec.Inputs) > 0 && !slices.ContainsFunc(strings.Split(string(rec.Text), "\n"), IsPostLine) {
			add("#INPUT", "a definition reads the file in %%post, and has none")
		}
		if len(rec.Tests) > 0 {
			add("#TEST", "a definition may not declare it; only a script recipe runs tests")
		}
	}

	// #TYPE: env is what `overlay freeze` produces from a writable overlay. No
	// recipe produces one, and DeriveType never returns it.
	if rec.DeclaredType != "" && artifact.Type(rec.DeclaredType) != rec.Type {
		if artifact.Type(rec.DeclaredType) == artifact.TypeEnv {
			add("#TYPE", "env is what `overlay freeze` produces from an environment overlay, and a recipe cannot declare it")
		} else {
			add("#TYPE", "%w", utils.Accepting(fmt.Errorf("%s, but the recipe is %s", rec.DeclaredType, rec.Type),
				fmt.Sprintf("; a recipe may declare %s or %s", artifact.TypeApp, artifact.TypeData)))
		}
	}
	if rec.Redistribute != "" && rec.Redistribute != "yes" && rec.Redistribute != "no" {
		add("#REDISTRIBUTE", "%w", utils.Accepting(fmt.Errorf("%s is not a value", rec.Redistribute), "; the values are yes and no"))
	}
	return out
}

// IsPostLine reports whether a definition's line starts a %post section, as Apptainer reads it.
func IsPostLine(line string) bool {
	words := strings.Fields(line)
	return len(words) > 0 && strings.EqualFold(words[0], "%post")
}

// lineOf is the line of the first header of key, or 0.
func lineOf(text []byte, key string) int {
	for _, a := range notation.Scan(text) {
		if a.Key == key {
			return a.Line
		}
	}
	return 0
}

// tokenProblems reports a placeholder in a header that is written wrong.
//   - A {{name}} that no #PH: axis or #VAR: fills would stay in the value as written. #TARGET: and #PH: are checked against each other elsewhere, and a ## comment is not read.
//   - A #VAR: fills only #INPUT:, #ENV: and #TEST:. The other headers are read without building, from the #PH: values alone.
//   - A single-brace {name} is not a placeholder, so it would stay as text. ${name} is a shell variable and is left alone.
//   - {prefix} is filled when the image is loaded, so only an #ENV: value takes it. A build and its tests read $CNT_BUILD_PREFIX.
func tokenProblems(text []byte, axes, vars []string) []error {
	var out []error
	for _, a := range notation.Scan(text) {
		if !slices.Contains(buildKeys(), a.Key) {
			continue
		}
		if a.Key != "#TARGET" && a.Key != "#PH" {
			for _, m := range placeholderToken.FindAllStringSubmatch(a.Value, -1) {
				switch {
				case slices.Contains(axes, m[1]):
				case !slices.Contains(vars, m[1]):
					out = append(out, notation.Errorf(a, "uses {{%s}}, which no #PH: or #VAR: declares", m[1]))
				case !slices.Contains(varKeys, a.Key):
					out = append(out, notation.Errorf(a, "uses {{%s}}, a #VAR:, which only #INPUT:, #ENV: and #TEST: take", m[1]))
				}
			}
		}
		rest := placeholderToken.ReplaceAllString(a.Value, "")
		for _, m := range singleToken.FindAllStringSubmatchIndex(rest, -1) {
			token := rest[m[2]:m[3]]
			switch {
			case m[0] > 0 && rest[m[0]-1] == '$', token == reservedPH && a.Key == "#ENV":
				continue
			case token == reservedPH:
				out = append(out, notation.Errorf(a, "uses {prefix}, which is filled only when the image is loaded; read $CNT_BUILD_PREFIX"))
			default:
				out = append(out, notation.Errorf(a, "uses {%s}; a placeholder is written {{%s}}", token, token))
			}
		}
	}
	return out
}
