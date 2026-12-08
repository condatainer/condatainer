package recipe

import (
	"fmt"
	"strings"

	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
)

// EnvVar is one #ENV: contribution. Segments keep {prefix} intact, since the
// mount path is not known until the artifact is loaded.
type EnvVar struct {
	Key      string
	Segments []Segment
	Note     string // desc=: what the variable holds, tokens and all
}

// Segment is a run of literal text, or a {{token}} when IsToken. Its Text is the name inside the braces.
type Segment struct {
	Text    string
	IsToken bool
}

// Value renders the segments with tokens substituted from vars. A token with no
// entry is left in braces as written. {prefix} is literal text, so it always survives to the manifest.
func (e EnvVar) Value(vars map[string]string) string {
	var b strings.Builder
	for _, s := range e.Segments {
		switch v, ok := vars[s.Text]; {
		case !s.IsToken:
			b.WriteString(s.Text)
		case ok:
			b.WriteString(v)
		default:
			b.WriteString("{{")
			b.WriteString(s.Text)
			b.WriteString("}}")
		}
	}
	return b.String()
}

// envLine is an #ENV: line: the variable, value= for what it is set to, and desc= for what it holds.
type envLine struct {
	Name  string `part:",value" doc:"the variable name. 'PATH' cannot be set"`
	Value string `part:"value" doc:"Required. What the variable is set to. '{prefix}' is where the overlay is mounted."`
	Desc  string `part:"desc" doc:"What the variable holds."`
	Line  int    `part:",line"`
}

// readEnv checks one #ENV: line. lines holds the line of each name read so far.
//   - The name is a variable name, and a name set twice is refused, naming both lines.
//   - PATH is refused, since it is built when the container starts and a recorded value would be ignored.
//   - value= is required. It keeps its {{name}} tokens until a build fills them, and {prefix} stays until the image is loaded.
func readEnv(line envLine, lines map[string]int) (EnvVar, error) {
	fail := func(format string, args ...any) (EnvVar, error) {
		return EnvVar{}, notation.ErrorAt("#ENV", line.Line, format, args...)
	}
	switch {
	case !utils.IsVariableName(line.Name):
		return fail("%w", utils.Accepting(fmt.Errorf("%q is not a variable name", line.Name), ": letters, digits and underscores, not starting with a digit"))
	case line.Name == "PATH":
		return fail("PATH cannot be set, since CondaTainer builds it")
	case line.Value == "":
		return fail("value= is required")
	}
	if first, dup := lines[line.Name]; dup {
		return fail("%s is set on line %d too", line.Name, first)
	}
	lines[line.Name] = line.Line
	return EnvVar{Key: line.Name, Segments: tokenize(line.Value), Note: line.Desc}, nil
}

// tokenize splits text into literal runs and {{token}} runs. A single-brace {prefix} stays in a literal run.
func tokenize(text string) []Segment {
	var out []Segment
	last := 0
	for _, m := range placeholderToken.FindAllStringSubmatchIndex(text, -1) {
		if m[0] > last {
			out = append(out, Segment{Text: text[last:m[0]]})
		}
		out = append(out, Segment{Text: text[m[2]:m[3]], IsToken: true})
		last = m[1]
	}
	if last < len(text) {
		out = append(out, Segment{Text: text[last:]})
	}
	return out
}
