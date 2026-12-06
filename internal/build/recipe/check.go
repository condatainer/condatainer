package recipe

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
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
//   - They are checked when the file is read, so a recipe that breaks one is skipped by a directory source and never reaches a build.
//   - #TARGET: and #PH: agree, and every {name} in a header is a #PH: axis.
//   - The script never writes ${name} for an axis, which the fill would change.
//   - A definition declares no #SOURCE: and no #TEST:. Apptainer builds it from its own bootstrap, so nothing would fetch or run them.
//   - #TYPE: agrees with the type, and #REDISTRIBUTE: is yes or no. A typo read as silence would build or publish what the author did not mean.
func (rec *Recipe) problems(isDef, axesRead bool) []error {
	var out []error
	if axesRead {
		axes := slices.Collect(maps.Keys(rec.Axes))
		slices.Sort(axes)
		out = append(out, placeholderProblems(rec)...)
		out = append(out, tokenProblems(rec.Text, axes)...)
		out = append(out, shellVarProblems(rec.Text, axes)...)
	}
	add := func(key, format string, args ...any) {
		out = append(out, notation.ErrorAt(key, lineOf(rec.Text, key), format, args...))
	}

	if isDef {
		if len(rec.Sources) > 0 {
			add("#SOURCE", "a definition may not declare it; only a script recipe fetches sources")
		}
		if len(rec.Tests) > 0 {
			add("#TEST", "a definition may not declare it; only a script recipe runs tests")
		}
	}

	// #TYPE: env is what `overlay freeze` produces from a writable overlay. No
	// recipe produces one, and DeriveType never returns it.
	if rec.DeclaredType != "" && artifact.Type(rec.DeclaredType) != rec.Type {
		if artifact.Type(rec.DeclaredType) == artifact.TypeEnv {
			add("#TYPE", "env is what `overlay freeze` produces from a writable overlay, and a recipe cannot declare it")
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

// lineOf is the line of the first header of key, or 0.
func lineOf(text []byte, key string) int {
	for _, a := range notation.Scan(text) {
		if a.Key == key {
			return a.Line
		}
	}
	return 0
}

// tokenProblems reports a {name} in a header that no #PH: axis fills, which would stay in the value as written.
//   - #TARGET: and #PH: are checked against each other elsewhere, and a ## comment is not read.
//   - {prefix} is filled when the image is loaded, so only an #ENV: value takes it. A build and its tests read $CNT_BUILD_PREFIX.
func tokenProblems(text []byte, axes []string) []error {
	var out []error
	for _, a := range notation.Scan(text) {
		if a.Key == "#TARGET" || a.Key == "#PH" || !slices.Contains(buildKeys, a.Key) {
			continue
		}
		for _, m := range placeholderToken.FindAllStringSubmatchIndex(a.Value, -1) {
			token := a.Value[m[2]:m[3]]
			switch {
			case m[0] > 0 && a.Value[m[0]-1] == '$':
				continue
			case token == reservedPH && a.Key == "#ENV", slices.Contains(axes, token):
				continue
			case token == reservedPH:
				out = append(out, notation.Errorf(a, "uses {prefix}, which is filled only when the image is loaded; read $CNT_BUILD_PREFIX"))
			default:
				out = append(out, notation.Errorf(a, "uses {%s}, which no #PH: declares", token))
			}
		}
	}
	return out
}

// shellVarProblems reports a ${name} anywhere in the recipe whose name is a #PH: axis.
//   - The fill replaces every {name}, so the shell variable would silently become $ and the value.
func shellVarProblems(text []byte, axes []string) []error {
	var out []error
	for i, line := range strings.Split(string(text), "\n") {
		for _, axis := range axes {
			if strings.Contains(line, "${"+axis+"}") {
				out = append(out, &notation.Error{Line: i + 1, Err: fmt.Errorf("${%s} is a shell variable, but {%s} is filled from #PH: %s; rename the variable", axis, axis, axis)})
			}
		}
	}
	return out
}
