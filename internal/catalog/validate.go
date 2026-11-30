package catalog

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/notation"
)

// ErrInvalidRecipe reports a recipe that does not read, or that declares something its type may not.
var ErrInvalidRecipe = errors.New("catalog: invalid recipe")

// ErrUnsupportedArch reports a recipe that does not build on this machine's architecture.
var ErrUnsupportedArch = errors.New("catalog: recipe does not build on this architecture")

// problems reports the rules the recipe breaks across its lines, after every line has read.
//   - They are checked when the file is read, so a recipe that breaks one is skipped by a directory source and never reaches a build.
//   - #TARGET: and #PH: agree, and every {name} in a header is a #PH: axis.
//   - The script never writes ${name} for an axis, which the fill would change.
//   - A definition declares no #SOURCE: and no #TEST:. Apptainer builds it from its own bootstrap, so nothing would fetch or run them.
//   - #TYPE: agrees with the type, and #REDISTRIBUTE: is yes or no. A typo read as silence would build or publish what the author did not mean.
func (rec *Recipe) problems(isDef bool) []string {
	axes := make([]string, 0, len(rec.Axes))
	for name := range rec.Axes {
		axes = append(axes, name)
	}
	out := placeholderProblems(rec)
	out = append(out, tokenProblems(rec.Text, axes)...)
	out = append(out, shellVarProblems(rec.Text, axes)...)

	if isDef {
		if len(rec.Sources) > 0 {
			out = append(out, "a definition may not declare #SOURCE:; only a script recipe fetches sources")
		}
		if len(rec.Tests) > 0 {
			out = append(out, "a definition may not declare #TEST:; only a script recipe runs tests")
		}
	}

	// #TYPE: env is what `overlay freeze` produces from a writable overlay. No
	// recipe produces one, and DeriveType never returns it.
	if rec.DeclaredType != "" && artifact.Type(rec.DeclaredType) != rec.Type {
		if artifact.Type(rec.DeclaredType) == artifact.TypeEnv {
			out = append(out, "#TYPE: env is what `overlay freeze` produces from a writable overlay, and a recipe cannot declare it")
		} else {
			out = append(out, fmt.Sprintf("#TYPE: %s, but the recipe is %s; a recipe may declare %s or %s",
				rec.DeclaredType, rec.Type, artifact.TypeApp, artifact.TypeData))
		}
	}
	if rec.Redistribute != "" && rec.Redistribute != "yes" && rec.Redistribute != "no" {
		out = append(out, fmt.Sprintf("#REDISTRIBUTE: %s; the values are yes and no", rec.Redistribute))
	}
	return out
}

// tokenProblems reports a {name} in a header that no #PH: axis fills, which would stay in the value as written.
//   - #TARGET: and #PH: are checked against each other elsewhere, and a ## comment is not read.
//   - {prefix} is filled when the image is loaded, so only an #ENV: value takes it. A build and its tests read $CNT_BUILD_PREFIX.
func tokenProblems(text []byte, axes []string) []string {
	var out []string
	for _, a := range notation.Scan(text) {
		if a.Key == "#TARGET" || a.Key == "#PH" || !slices.Contains(buildKeys, a.Key) {
			continue
		}
		for _, m := range placeholderToken.FindAllStringSubmatchIndex(a.Value, -1) {
			token := a.Value[m[2]:m[3]]
			var problem error
			switch {
			case m[0] > 0 && a.Value[m[0]-1] == '$':
				continue
			case token == reservedPH && a.Key == "#ENV", slices.Contains(axes, token):
				continue
			case token == reservedPH:
				problem = notation.Errorf(a, "uses {prefix}, which is filled only when the image is loaded; read $CNT_BUILD_PREFIX")
			default:
				problem = notation.Errorf(a, "uses {%s}, which no #PH: declares", token)
			}
			if !slices.Contains(out, problem.Error()) {
				out = append(out, problem.Error())
			}
		}
	}
	return out
}

// shellVarProblems reports a ${name} anywhere in the recipe whose name is a #PH: axis.
//   - The fill replaces every {name}, so the shell variable would silently become $ and the value.
func shellVarProblems(text []byte, axes []string) []string {
	var out []string
	for i, line := range strings.Split(string(text), "\n") {
		for _, axis := range axes {
			if strings.Contains(line, "${"+axis+"}") {
				out = append(out, fmt.Sprintf("line %d: ${%s} is a shell variable, but {%s} is filled from #PH: %s; rename the variable", i+1, axis, axis, axis))
			}
		}
	}
	return out
}
