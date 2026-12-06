package mount

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

var (
	// ErrBind marks a bind that is not host[:container[:ro|rw]].
	ErrBind = errors.New("not a host[:container[:ro|rw]] bind")
	// ErrBindVar marks a $ or a variable that a bind cannot be filled in with.
	ErrBindVar = errors.New("bind variable cannot be used")
)

// BindSpec is one bind in its parts.
type BindSpec struct {
	Host string
	Dest string // the container path, empty when only a host path is written
	Mode string // "ro", "rw" or empty
}

// String is the bind as host[:container[:ro|rw]].
func (b BindSpec) String() string {
	out := b.Host
	if b.Dest != "" {
		out += ":" + b.Dest
	}
	if b.Mode != "" {
		out += ":" + b.Mode
	}
	return out
}

// ParseBind reads a bind in which a $ is part of a path.
//   - host::ro and host::rw are short for host:host:ro and host:host:rw.
func ParseBind(spec string) (BindSpec, error) {
	return parseBind(spec, false)
}

// ParseVarBind reads a bind that Fill fills in, where a $ only starts $VAR or ${VAR}.
//   - The line is split as written, so a variable is text within one part.
//   - A container path or third part that holds a variable is checked once it is filled in.
func ParseVarBind(spec string) (BindSpec, error) {
	if strings.Count(spec, "$") != len(VarRefs(spec)) {
		return BindSpec{}, fmt.Errorf("%w: a $ may only start $VAR or ${VAR}", ErrBindVar)
	}
	return parseBind(spec, true)
}

func parseBind(spec string, vars bool) (BindSpec, error) {
	parts := strings.Split(spec, ":")
	switch {
	case strings.Contains(spec, ","):
		return BindSpec{}, fmt.Errorf("%w: it holds a comma", ErrBind)
	case len(parts) > 3:
		return BindSpec{}, fmt.Errorf("%w: it has more than three parts", ErrBind)
	case parts[0] == "":
		return BindSpec{}, fmt.Errorf("%w: the host path is empty", ErrBind)
	case len(parts) > 1 && parts[len(parts)-1] == "":
		return BindSpec{}, fmt.Errorf("%w: its last part is empty", ErrBind)
	}
	b := BindSpec{Host: parts[0]}
	if len(parts) > 1 {
		b.Dest = parts[1]
	}
	if len(parts) == 3 {
		b.Mode = parts[2]
		if b.Dest == "" {
			b.Dest = b.Host
		}
	}
	return b, b.check(vars)
}

// check refuses a container path that is not absolute and a third part that is not ro or rw. With vars, one that a variable decides passes.
func (b BindSpec) check(vars bool) error {
	if b.Dest != "" && !filepath.IsAbs(b.Dest) && !(vars && strings.HasPrefix(b.Dest, "$")) {
		return fmt.Errorf("%w: the container path %q is not absolute", ErrBind, b.Dest)
	}
	if b.Mode != "" && b.Mode != "ro" && b.Mode != "rw" && !(vars && strings.Contains(b.Mode, "$")) {
		return fmt.Errorf("%w: the third part is ro or rw, not %q", ErrBind, b.Mode)
	}
	return nil
}

// Fill replaces the variables of each part with their values, and checks the bind that results.
//   - A variable that is unset or empty is refused.
//   - A value holding : or , is refused, since a variable never adds a part or a bind.
func (b BindSpec) Fill(lookup func(string) (string, bool)) (BindSpec, error) {
	var err error
	for _, part := range []*string{&b.Host, &b.Dest, &b.Mode} {
		if *part, err = fillPart(*part, lookup); err != nil {
			return BindSpec{}, err
		}
	}
	return b, b.check(false)
}

// FillTarget fills in only the part that says where the bind appears: the container path, or the host path when none is written.
func (b BindSpec) FillTarget(lookup func(string) (string, bool)) (BindSpec, error) {
	var out BindSpec
	var err error
	if b.Dest != "" {
		out.Dest, err = fillPart(b.Dest, lookup)
	} else {
		out.Host, err = fillPart(b.Host, lookup)
	}
	return out, err
}

func fillPart(part string, lookup func(string) (string, bool)) (string, error) {
	var out strings.Builder
	last := 0
	for _, ref := range VarRefs(part) {
		value, set := lookup(ref.Name)
		switch {
		case !set:
			return "", fmt.Errorf("%w: $%s is not set", ErrBindVar, ref.Name)
		case value == "":
			return "", fmt.Errorf("%w: $%s is empty", ErrBindVar, ref.Name)
		case strings.ContainsAny(value, ":,"):
			return "", fmt.Errorf("%w: the value of $%s holds ':' or ','", ErrBindVar, ref.Name)
		}
		out.WriteString(part[last:ref.Start])
		out.WriteString(value)
		last = ref.End
	}
	out.WriteString(part[last:])
	return out.String(), nil
}

// VarRef is a $NAME or ${NAME} found at s[Start:End].
type VarRef struct {
	Name       string
	Start, End int
}

// VarRefs lists each $NAME and ${NAME} of s, in order. Any other $ is not listed.
func VarRefs(s string) []VarRef {
	var out []VarRef
	for i := 0; i < len(s); i++ {
		if s[i] != '$' {
			continue
		}
		start := i + 1
		braced := start < len(s) && s[start] == '{'
		if braced {
			start++
		}
		end := start
		for end < len(s) && isNameByte(s[end], end > start) {
			end++
		}
		if end == start || braced && (end >= len(s) || s[end] != '}') {
			continue
		}
		ref := VarRef{Name: s[start:end], Start: i, End: end}
		if braced {
			ref.End++
		}
		out = append(out, ref)
		i = ref.End - 1
	}
	return out
}

func isNameByte(c byte, digits bool) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || digits && c >= '0' && c <= '9'
}
