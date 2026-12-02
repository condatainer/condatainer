package utils

import (
	"fmt"
	"strings"
	"sync"
)

// HeaderEnd returns how many leading lines form the header block: blank lines and comment lines, up to the first line of code.
//   - The shebang is a comment, so it belongs to the block.
//   - Schedulers read their directives the same way, so a script means one thing whoever reads it.
func HeaderEnd(lines []string) int {
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line != "" && !strings.HasPrefix(line, "#") {
			return i
		}
	}
	return len(lines)
}

// IgnoredLine is a line no reader honors, and Text says what it is and why.
type IgnoredLine struct {
	Line int
	Text string
}

// AfterHeader is the ignored line what, written after the header block.
func AfterHeader(line int, what string) IgnoredLine {
	return IgnoredLine{Line: line, Text: what + " after the first command; move it up into the header"}
}

var warnedIgnored sync.Map

// WarnIgnoredLines prints one warning naming the ignored lines of path, each once per process.
func WarnIgnoredLines(path string, lines []IgnoredLine) {
	var out []string
	for _, l := range lines {
		line := fmt.Sprintf("%s:%d: %s", path, l.Line, l.Text)
		if _, seen := warnedIgnored.LoadOrStore(line, true); !seen {
			out = append(out, line)
		}
	}
	if len(out) > 0 {
		PrintWarning("Ignored lines in %s:\n%s", path, strings.Join(out, "\n"))
	}
}
