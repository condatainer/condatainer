package utils

import (
	"regexp"
	"strings"
)

// plainWord matches a word that needs no quoting in a shell command.
var plainWord = regexp.MustCompile(`^[A-Za-z0-9_./:=+@%-]+$`)

// ShellQuote wraps s in single quotes for a POSIX shell. fish reads the same
// word when s holds no backslash.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ShellWord renders s as one shell word, quoted unless it is plainly safe.
func ShellWord(s string) string {
	if plainWord.MatchString(s) {
		return s
	}
	return ShellQuote(s)
}

// ShellWords renders each value as one shell word, space separated.
func ShellWords(values []string) string {
	words := make([]string, len(values))
	for i, v := range values {
		words[i] = ShellWord(v)
	}
	return strings.Join(words, " ")
}
