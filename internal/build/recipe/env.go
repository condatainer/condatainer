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

// envLine is an #ENV: line: the variable, value= for what it is set to, and desc= for what it holds.
type envLine struct {
	Name  string `part:",value"`
	Value string `part:"value"`
	Desc  string `part:"desc"`
	Line  int    `part:",line"`
}

// readEnv checks one #ENV: line. lines holds the line of each name read so far.
//   - The name is a variable name, and a name set twice is refused, naming both lines.
//   - PATH is refused, since it is built when the container starts and a recorded value would be ignored.
//   - value= is required. It keeps its {name} tokens, and {prefix} stays until the image is loaded.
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
