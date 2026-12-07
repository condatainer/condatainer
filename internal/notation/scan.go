// Package notation reads the `#KEY: value options ## comment` header lines of
// recipes, run scripts and helper scripts, and decodes each line into a struct.
package notation

import (
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/utils"
)

// Annotation is one `#KEY: value ## note` line of a header block, with its continued lines joined.
type Annotation struct {
	// Key includes its '#', as "#DEP".
	Key string
	// Value is the text after the colon, up to the first `##` outside a quoted span, trimmed.
	Value string
	// Note is the text after that `##`. No program reads it.
	Note string
	// Line is the 1-based line the annotation starts on.
	Line int
	// Err is why the annotation could not be read whole. Decode returns it.
	Err error
}

// Scan returns every annotation in the header block of text, in the order written.
//   - The header block is the one HeaderEnd finds: blank and comment lines, up to the first line of code.
//   - A line qualifies when, after leading blanks, it is '#', an upper-case key, then ':'.
//   - A line that ends in a backslash continues on the next line, which must be a comment line and not a header.
//     The backslash, the line break, and the next line's leading `#` and blanks are dropped.
func Scan(text []byte) []Annotation {
	lines := strings.Split(string(text), "\n")
	return scanLines(lines, 0, HeaderEnd(lines))
}

// Stray returns the annotations after the header block, which no reader honors.
// With keys, only annotations with those keys are returned.
func Stray(text []byte, keys ...string) []Annotation {
	lines := strings.Split(string(text), "\n")
	stray := scanLines(lines, HeaderEnd(lines), len(lines))
	if len(keys) == 0 {
		return stray
	}
	var out []Annotation
	for _, a := range stray {
		if slices.Contains(keys, a.Key) {
			out = append(out, a)
		}
	}
	return out
}

// WarnStray warns once for each annotation in stray, naming the file and the line.
func WarnStray(path string, stray []Annotation) {
	lines := make([]utils.IgnoredLine, len(stray))
	for i, a := range stray {
		lines[i] = utils.AfterHeader(a.Line, a.Key+":")
	}
	utils.WarnIgnoredLines(path, lines)
}

func scanLines(lines []string, from, to int) []Annotation {
	var out []Annotation
	for i := from; i < to; i++ {
		h, ok := readHeader(lines, i, to)
		if !ok {
			continue
		}
		a := Annotation{Key: h.Key, Line: i + 1, Err: h.Err}
		a.Value, a.Note = splitNote(h.Rest)
		out = append(out, a)
		i = h.Last
	}
	return out
}

// readHeader reads the header that starts on line i of a block that ends at line to, with its continued lines joined.
func readHeader(lines []string, i, to int) (Layout, bool) {
	key, rest, ok := cutKey(trimLine(lines[i]))
	if !ok {
		return Layout{}, false
	}
	h := Layout{Key: key, First: i, Last: i}
	for noteStart(rest) < 0 && strings.HasSuffix(rest, `\`) {
		next, err := continuation(lines, h.Last+1, to)
		if err != nil {
			h.Err = err
			break
		}
		rest = rest[:len(rest)-1] + next
		h.Last++
	}
	h.Lead = lines[i][:len(lines[i])-len(strings.TrimLeft(lines[i], " \t"))+len(key)+1]
	h.Rest = rest
	return h, true
}

func trimLine(s string) string {
	return strings.TrimLeft(strings.TrimSuffix(s, "\r"), " \t")
}

// continuation returns line j without its leading `#` and blanks, when it may continue a header in a block that ends at line to.
func continuation(lines []string, j, to int) (string, error) {
	if j >= len(lines) || j == len(lines)-1 && lines[j] == "" {
		return "", utils.Refuse(ErrContinuation, "the line ends in a backslash, but nothing follows it")
	}
	line := trimLine(lines[j])
	if j >= to || !strings.HasPrefix(line, "#") {
		return "", utils.Refuse(ErrContinuation, "the line ends in a backslash, but line %d is not a comment line", j+1)
	}
	if _, _, header := cutKey(line); header {
		return "", utils.Refuse(ErrContinuation, "the line ends in a backslash, but line %d is a header of its own", j+1)
	}
	return strings.TrimLeft(line[1:], " \t"), nil
}

// cutKey splits `#KEY:rest`, requiring an upper-case key right after the '#'.
// A shebang or a prose comment with a colon is not a key.
func cutKey(line string) (key, rest string, ok bool) {
	if !strings.HasPrefix(line, "#") {
		return "", "", false
	}
	body, rest, ok := strings.Cut(line[1:], ":")
	if !ok || body == "" {
		return "", "", false
	}
	for _, r := range body {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' {
			return "", "", false
		}
	}
	return "#" + body, rest, true
}

// splitNote separates a value from its `##` note.
func splitNote(s string) (value, note string) {
	if i := noteStart(s); i >= 0 {
		return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+2:])
	}
	return strings.TrimSpace(s), ""
}

// noteStart returns where the `##` note of s starts, or -1.
// A `##` inside a quoted span is text, and a span that never closes runs to the end.
func noteStart(s string) int {
	wordStart := 0
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == ' ' || s[i] == '\t':
			wordStart = i + 1
		case strings.HasPrefix(s[i:], "##"):
			return i
		case opensSpan(s, i, wordStart):
			end := spanEnd(s, i)
			if end < 0 {
				return -1
			}
			i = end
		}
	}
	return -1
}

// splitWords splits a declaration's value into words at blanks.
//   - A single quote opens a span only right after the first `=` of its word, as in desc='IGV version'. A quote anywhere else is text.
//   - A span keeps its blanks and loses its quotes, and two single quotes inside it are one quote. The word ends at the closing quote.
func splitWords(s string) ([]string, error) {
	var words []string
	var word strings.Builder
	inWord, wordStart := false, 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == ' ' || c == '\t':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
			wordStart = i + 1
		case opensSpan(s, i, wordStart):
			end := spanEnd(s, i)
			if end < 0 {
				return nil, utils.Refuse(ErrSyntax, "a quote after %q never closes", s[wordStart:i])
			}
			if end+1 < len(s) && s[end+1] != ' ' && s[end+1] != '\t' {
				return nil, utils.Refuse(ErrSyntax, "text follows the closing quote of %q", s[wordStart:end+1])
			}
			word.WriteString(strings.ReplaceAll(s[i+1:end], "''", "'"))
			i = end
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		words = append(words, word.String())
	}
	return words, nil
}

// opensSpan reports whether the quote at s[i] opens a span: it directly follows the first `=` of the word that starts at wordStart.
func opensSpan(s string, i, wordStart int) bool {
	return s[i] == '\'' && i > wordStart && strings.IndexByte(s[wordStart:i], '=') == i-1-wordStart
}

// spanEnd returns the index of the quote that closes the span opened at s[open], or -1.
func spanEnd(s string, open int) int {
	for j := open + 1; j < len(s); j++ {
		if s[j] != '\'' {
			continue
		}
		if j+1 < len(s) && s[j+1] == '\'' {
			j++
			continue
		}
		return j
	}
	return -1
}
