package notation

import (
	"strings"

	"github.com/condatainer/condatainer/internal/utils"
)

// Assignment reads a `NAME=value ## note` line, as a `.env` file writes one.
//   - ok is false for a line with no `=`, which sets nothing.
//   - Blanks around the name, around `=` and at the ends of an unquoted value are dropped, and blanks inside the value stay.
//   - An unquoted value ends at the first `##`.
//   - A quote right after `=` opens a span around the whole value, read as a header option reads it. A `##` inside is text, and text after the closing quote other than a `##` note is refused.
//   - The name is not checked.
func Assignment(line string) (name, value, note string, ok bool, err error) {
	name, rest, found := strings.Cut(line, "=")
	if !found {
		return "", "", "", false, nil
	}
	name = strings.TrimSpace(name)
	rest = strings.TrimLeft(rest, " \t")
	if !isSpanStart(rest) {
		value, note, _ = strings.Cut(rest, "##")
		return name, strings.TrimSpace(value), strings.TrimSpace(note), true, nil
	}
	end := spanEnd(rest, 0)
	if end < 0 {
		return "", "", "", true, utils.Refuse(ErrSyntax, "the quote after %q never closes", name+"=")
	}
	after := strings.TrimSpace(rest[end+1:])
	switch {
	case after == "":
	case strings.HasPrefix(after, "##"):
		note = strings.TrimSpace(after[2:])
	default:
		return "", "", "", true, utils.Refuse(ErrSyntax, "text follows the closing quote of %q", rest[:end+1])
	}
	return name, unspan(rest[:end+1]), note, true, nil
}

// FormatAssignment writes a line that Assignment reads back as name, value and note.
//   - The value is quoted only when it needs it: it holds `##`, starts or ends with a blank, or starts with a quote.
//   - A quote the value does not hold is used, and else the single quote, doubled inside.
//   - A note follows after two blanks.
func FormatAssignment(name, value, note string) string {
	if strings.Contains(value, "##") || strings.TrimSpace(value) != value || isSpanStart(value) {
		quote := "'"
		if strings.Contains(value, "'") && !strings.Contains(value, `"`) {
			quote = `"`
		}
		value = quote + strings.ReplaceAll(value, quote, quote+quote) + quote
	}
	if note == "" {
		return name + "=" + value
	}
	return name + "=" + value + "  ## " + note
}
