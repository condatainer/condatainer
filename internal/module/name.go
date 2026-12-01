package module

import (
	"errors"
	"fmt"
	"strings"
)

// ErrInvalidName is returned for a name or a version that breaks the character rule.
var ErrInvalidName = errors.New("invalid name")

// Name is a module name as a header writes it: parts separated by /, each by the character rule, or an overlay path as written.
type Name string

// UnmarshalText reads a module name. A {name} token is accepted, for a build recipe to fill.
func (m *Name) UnmarshalText(text []byte) error {
	s := string(text)
	if !IsPathDep(s) {
		if err := CheckName(s, true); err != nil {
			return err
		}
	}
	*m = Name(s)
	return nil
}

// Version is one version, such as a min= floor, by the character rule of a name's part.
type Version string

// UnmarshalText reads a version. It is one part, so it holds no /.
func (v *Version) UnmarshalText(text []byte) error {
	s := string(text)
	if s == "" {
		return fmt.Errorf("%w: an empty version", ErrInvalidName)
	}
	if err := checkPart(s, false, false); err != nil {
		return err
	}
	*v = Version(s)
	return nil
}

// CheckName reports whether name follows the character rule. The error names the part or the character, and the caller names the value.
//   - Parts are separated by /. The first part starts with a letter.
//   - Every part is letters, digits, ., _, - and +, starts with a letter or a digit, and has no --, which separates parts in a file name.
//   - With tokens, a {name} token stands in a part, for a build recipe to fill.
func CheckName(name string, tokens bool) error {
	if name == "" {
		return fmt.Errorf("%w: an empty name", ErrInvalidName)
	}
	for i, part := range strings.Split(name, "/") {
		if err := checkPart(part, i == 0, tokens); err != nil {
			return err
		}
	}
	return nil
}

// CheckPart reports whether part follows the character rule of a part after the first, such as a #PH: value that fills a token.
func CheckPart(part string) error { return checkPart(part, false, false) }

// checkPart checks one part of a name. A token counts as a letter.
func checkPart(part string, first, tokens bool) error {
	if part == "" {
		return fmt.Errorf("%w: an empty part", ErrInvalidName)
	}
	if strings.Contains(part, "--") {
		return fmt.Errorf("%w: -- separates parts in a file name", ErrInvalidName)
	}
	if tokens {
		var err error
		if part, err = fillTokens(part); err != nil {
			return err
		}
	}
	for _, r := range part {
		if r > 0x7f {
			return fmt.Errorf("%w: %q contains a non-ASCII character", ErrInvalidName, part)
		}
	}
	switch c := part[0]; {
	case first && !isLetter(c):
		return fmt.Errorf("%w: %q starts with %q, and a name starts with a letter", ErrInvalidName, part, c)
	case !isLetter(c) && !isDigit(c):
		return fmt.Errorf("%w: %q starts with %q, and a part starts with a letter or a digit", ErrInvalidName, part, c)
	}
	for _, r := range part {
		if !isLetter(byte(r)) && !isDigit(byte(r)) && !strings.ContainsRune("._-+", r) {
			return fmt.Errorf("%w: %q is not allowed", ErrInvalidName, r)
		}
	}
	return nil
}

// fillTokens replaces each {name} token of part with a letter, and refuses a brace that opens no token.
func fillTokens(part string) (string, error) {
	var b strings.Builder
	for {
		open := strings.IndexAny(part, "{}")
		if open < 0 {
			return b.String() + part, nil
		}
		end := strings.IndexByte(part[open:], '}')
		if part[open] != '{' || end < 0 || !IsTokenName(part[open+1:open+end]) {
			return "", fmt.Errorf("%w: %q is not a {name} token", ErrInvalidName, part)
		}
		b.WriteString(part[:open])
		b.WriteByte('x')
		part = part[open+end+1:]
	}
}

// IsTokenName reports whether s is lower-case letters, digits and underscores: the name of a {name} token and of the #PH: axis behind it.
func IsTokenName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}

func isDigit(c byte) bool  { return c >= '0' && c <= '9' }
func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
