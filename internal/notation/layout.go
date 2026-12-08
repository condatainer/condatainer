package notation

import (
	"strings"

	"github.com/condatainer/condatainer/internal/utils"
)

// Layout is a header as the author wrote it, with its continued lines joined.
type Layout struct {
	Key  string // with its '#', as "#DEP"
	Lead string // the first line up to and including the colon, so the indent and the key
	Rest string // the text after the colon, as written: blanks, words and the `##` note
	// First and Last are the lines the header covers, 0-based, Last included.
	First, Last int
	// Err is why a continued line could not be joined. Last is then the last line that was.
	Err   error
	spans []span
}

// span says that Rest[at:at+n] is line, from column col, both 0-based.
type span struct{ at, line, col, n int }

// locate is where Rest[at:at+n] is written. ok is false when it is not all on one line.
func (h Layout) locate(at, n int) (line, col int, ok bool) {
	for _, s := range h.spans {
		if at >= s.at && at+n <= s.at+s.n {
			return s.line, s.col + at - s.at, true
		}
	}
	return 0, 0, false
}

// Layouts returns each header of the block of lines, in the order written.
func Layouts(lines []string) []Layout {
	var out []Layout
	to := HeaderEnd(lines)
	for i := 0; i < to; i++ {
		if h, ok := readHeader(lines, i, to); ok {
			out = append(out, h)
			i = h.Last
		}
	}
	return out
}

// NoteWraps returns each header whose `##` note ends in a backslash with a comment line below, which no header takes in.
// The Line of each is the 1-based line that ends in the backslash.
func NoteWraps(text []byte) []Annotation {
	lines := strings.Split(string(text), "\n")
	to := HeaderEnd(lines)
	var out []Annotation
	for _, h := range Layouts(lines) {
		next := h.Last + 1
		if noteStart(h.Rest) < 0 || !strings.HasSuffix(h.Rest, `\`) || next >= to || !strings.HasPrefix(trimLine(lines[next]), "#") {
			continue
		}
		if _, _, header := cutKey(trimLine(lines[next])); !header {
			out = append(out, Annotation{Key: h.Key, Line: h.Last + 1})
		}
	}
	return out
}

// Pieces cuts the text after a header's colon into its words, the blanks around them, and the note.
//   - pad has one more entry than words: pad[0] comes before the first word, and pad[i+1] after words[i].
//   - A word keeps its quotes as written. Joined back with pad and the note, the pieces are the text again.
//   - note starts at its `##`, and is "" when there is none.
func Pieces(rest string) (words, pad []string, note string, err error) {
	if i := noteStart(rest); i >= 0 {
		rest, note = rest[:i], rest[i:]
	}
	blank := func(c byte) bool { return c == ' ' || c == '\t' }
	i := 0
	for {
		start := i
		for i < len(rest) && blank(rest[i]) {
			i++
		}
		pad = append(pad, rest[start:i])
		if i == len(rest) {
			return words, pad, note, nil
		}
		wordStart := i
		for i < len(rest) && !blank(rest[i]) {
			if opensSpan(rest, i, wordStart) {
				end := spanEnd(rest, i)
				if end < 0 {
					return nil, nil, "", utils.Refuse(ErrSyntax, "a quote after %q never closes", rest[wordStart:i])
				}
				i = end
			}
			i++
		}
		words = append(words, rest[wordStart:i])
	}
}

// JoinPieces is the inverse of Pieces.
func JoinPieces(words, pad []string, note string) string {
	var b strings.Builder
	for i, w := range words {
		b.WriteString(pad[i])
		b.WriteString(w)
	}
	b.WriteString(pad[len(words)])
	b.WriteString(note)
	return b.String()
}
