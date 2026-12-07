package notation

import "strings"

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
