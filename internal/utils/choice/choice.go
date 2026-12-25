// Package choice holds the fixed values a flag or an argument takes, for its check, its help and its completion.
package choice

import (
	"fmt"
	"slices"
	"strings"
)

// Option is one value and the other spellings it is typed as.
type Option struct {
	Name string
	// Short is shown before the name, as in "u/user". Empty for none.
	Short string
	// Aliases are accepted and not shown.
	Aliases []string
}

// Set is the values something takes, in the order they are shown.
type Set []Option

// Of is the set of plain names, which have no other spelling.
func Of[T ~string](names ...T) Set {
	set := make(Set, len(names))
	for i, name := range names {
		set[i].Name = string(name)
	}
	return set
}

// Parse returns the name text selects, whatever its case. The error lists the choices and does not repeat text.
func (s Set) Parse(text string) (string, error) {
	typed := strings.ToLower(strings.TrimSpace(text))
	for _, option := range s {
		if typed != "" && (typed == option.Name || typed == option.Short || slices.Contains(option.Aliases, typed)) {
			return option.Name, nil
		}
	}
	return "", fmt.Errorf("use %s", s)
}

// Names lists the full name of every option.
func (s Set) Names() []string {
	names := make([]string, len(s))
	for i, option := range s {
		names[i] = option.Name
	}
	return names
}

// String lists the options as help shows them: "u/user, e/extra-root or r/cnt-root".
func (s Set) String() string {
	shown := s.Names()
	for i, option := range s {
		if option.Short != "" {
			shown[i] = option.Short + "/" + option.Name
		}
	}
	if len(shown) < 2 {
		return strings.Join(shown, "")
	}
	last := len(shown) - 1
	return strings.Join(shown[:last], ", ") + " or " + shown[last]
}
