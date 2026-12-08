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
//     A blank takes their place, unless the line already ends in a blank, a comma or `=` before the backslash.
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

// StrayLines is the ignored line of each annotation in stray.
func StrayLines(stray []Annotation) []utils.IgnoredLine {
	lines := make([]utils.IgnoredLine, len(stray))
	for i, a := range stray {
		lines[i] = utils.AfterHeader(a.Line, a.Key+":")
	}
	return lines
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
	h.spans = []span{spanOf(lines, i, rest, 0)}
	for noteStart(rest) < 0 && strings.HasSuffix(rest, `\`) {
		next, err := continuation(lines, h.Last+1, to)
		if err != nil {
			h.Err = err
			break
		}
		rest = rest[:len(rest)-1]
		h.spans[len(h.spans)-1].n--
		if rest != "" && !strings.ContainsRune(" \t,=", rune(rest[len(rest)-1])) {
			rest += " "
		}
		h.Last++
		h.spans = append(h.spans, spanOf(lines, h.Last, next, len(rest)))
		rest += next
	}
	h.Lead = lines[i][:len(lines[i])-len(strings.TrimLeft(lines[i], " \t"))+len(key)+1]
	h.Rest = rest
	return h, true
}

// spanOf places end, the end of line i, at offset at of the joined text.
func spanOf(lines []string, i int, end string, at int) span {
	return span{at: at, line: i, col: len(strings.TrimSuffix(lines[i], "\r")) - len(end), n: len(end)}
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

// splitWords splits a declaration's value into words at blanks, each as written, quotes included.
//   - A single or double quote opens a span where opensSpan says, as in desc='IGV version' or values="a b",c. A quote anywhere else is text.
//   - A span keeps its blanks. It ends its word, or a comma follows it.
func splitWords(s string) ([]string, error) {
	var words []string
	start := -1 // where the word being read starts
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == ' ' || s[i] == '\t':
			if start >= 0 {
				words = append(words, s[start:i])
				start = -1
			}
			continue
		case start < 0:
			start = i
		}
		if !opensSpan(s, i, start) {
			continue
		}
		end := spanEnd(s, i)
		if end < 0 {
			return nil, utils.Refuse(ErrSyntax, "a quote after %q never closes", s[start:i])
		}
		if end+1 < len(s) && !strings.ContainsRune(" \t,", rune(s[end+1])) {
			return nil, utils.Refuse(ErrSyntax, "text follows the closing quote of %q", s[start:end+1])
		}
		i = end
	}
	if start >= 0 {
		words = append(words, s[start:])
	}
	return words, nil
}

// isQuote reports whether c opens a span: a single or a double quote, which mean the same.
func isQuote(c byte) bool { return c == '\'' || c == '"' }

// opensSpan reports whether the quote at s[i] opens a span in the word that starts at wordStart.
// It does directly after the word's first `=`, and after a comma that follows that `=`, where a list entry starts.
func opensSpan(s string, i, wordStart int) bool {
	if !isQuote(s[i]) || i <= wordStart {
		return false
	}
	eq := strings.IndexByte(s[wordStart:i], '=')
	return eq >= 0 && (wordStart+eq == i-1 || s[i-1] == ',')
}

// spanEnd returns the index of the quote that closes the span opened at s[open], or -1.
// It is the same kind of quote, written once: twice is the quote itself.
func spanEnd(s string, open int) int {
	quote := s[open]
	for j := open + 1; j < len(s); j++ {
		if s[j] != quote {
			continue
		}
		if j+1 < len(s) && s[j+1] == quote {
			j++
			continue
		}
		return j
	}
	return -1
}

// unspan is the text inside a quoted span, quotes included in span. Its own quote written twice is one, and everything else is as written.
func unspan(span string) string {
	quote := span[:1]
	return strings.ReplaceAll(span[1:len(span)-1], quote+quote, quote)
}

// isSpanStart reports whether value begins with a quote.
func isSpanStart(value string) bool { return value != "" && isQuote(value[0]) }

// unquote is the value of an option that takes one value: a span around the whole of it is removed.
func unquote(value string) (string, error) {
	if !isSpanStart(value) {
		if strings.ContainsAny(value, " \t") {
			return "", utils.Refuse(ErrSyntax, "%q has a blank, so quote the whole value", value)
		}
		return value, nil
	}
	end := spanEnd(value, 0)
	if end != len(value)-1 {
		return "", utils.Refuse(ErrSyntax, "text follows the closing quote of %q", value[:end+1])
	}
	return unspan(value), nil
}

// listEntries splits the value of a list option at the commas outside quotes. An entry that is a span loses its quotes.
func listEntries(value string) []string {
	out := rawEntries(value)
	for i, entry := range out {
		out[i] = entryText(entry)
	}
	return out
}

// entryText is a list entry as written without its quotes, when it is one span.
func entryText(entry string) string {
	if len(entry) > 1 && isQuote(entry[0]) && spanEnd(entry, 0) == len(entry)-1 {
		return unspan(entry)
	}
	return entry
}

// rawEntries splits the value of a list option at the commas outside quotes, each entry as written.
func rawEntries(value string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(value); i++ {
		switch {
		case i == len(value) || value[i] == ',':
			out = append(out, value[start:i])
			start = i + 1
		case isQuote(value[i]) && i == start:
			if end := spanEnd(value, i); end >= 0 {
				i = end
			}
		}
	}
	return out
}

// dequote is a word with the quotes of its value removed, for a word that is not one of the options.
func dequote(word string) (string, error) {
	name, value, ok := strings.Cut(word, "=")
	if !ok || !isSpanStart(value) {
		return word, nil
	}
	value, err := unquote(value)
	return name + "=" + value, err
}
