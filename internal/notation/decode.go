package notation

import (
	"encoding"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/condatainer/condatainer/internal/utils"
)

// Decode fills dst, a pointer to a struct, from annotation a. The struct's tags say what it reads:
//   - `part:",text"`: the whole value as written, quotes included. Such a struct has no other tagged field.
//   - `part:",value"`: the first word of a declaration, and every word before the first option.
//   - `part:"name"`: the option name=value.
//   - `part:"prefix.*"`: a map from string, filled by every option prefix.NAME=value under the key NAME.
//   - `part:",line"`: an int, set to the line the annotation starts on, for a rule across lines.
//
// A field is a string, bool, int, []string, a pointer to one of them, or a type whose pointer has UnmarshalText.
// A pointer field stays nil when its option is absent.
//
// The struct's declared Changes apply: a renamed name or value reads as its new one, a deprecated one reads as written, and each gives a warning. A retired one is refused.
// Decode panics when dst is not a pointer to a struct, or when the struct's tags or changes break these rules.
func Decode(a Annotation, dst any) (warnings []*Error, err error) {
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Pointer || rv.IsNil() || rv.Elem().Kind() != reflect.Struct {
		panic(fmt.Sprintf("notation: Decode needs a pointer to a struct, not %T", dst))
	}
	p := planOf(rv.Elem().Type())
	if a.Err != nil {
		return nil, &Error{Key: a.Key, Line: a.Line, Err: a.Err}
	}
	s := rv.Elem()
	if p.line >= 0 {
		s.Field(p.line).SetInt(int64(a.Line))
	}
	if p.text >= 0 {
		if err := setText(s.Field(p.text), a.Value); err != nil {
			return nil, &Error{Key: a.Key, Line: a.Line, Err: err}
		}
		return nil, nil
	}
	return p.declaration(a, s)
}

// Text returns a text header's value as written, or the problem that kept its line from being read whole.
func Text(a Annotation) (string, error) {
	if a.Err != nil {
		return "", &Error{Key: a.Key, Line: a.Line, Err: a.Err}
	}
	return a.Value, nil
}

// plan is what a struct's tags say, read once for each type.
type plan struct {
	value, text, line int
	options           map[string]int
	prefixes          map[string]int
	changes           *changeSet
}

var plans sync.Map

func planOf(t reflect.Type) *plan {
	if p, ok := plans.Load(t); ok {
		return p.(*plan)
	}
	p, _ := plans.LoadOrStore(t, buildPlan(t))
	return p.(*plan)
}

func buildPlan(t reflect.Type) *plan {
	p := &plan{value: -1, text: -1, line: -1, options: map[string]int{}, prefixes: map[string]int{}}
	fail := func(f reflect.StructField, format string, args ...any) {
		panic(fmt.Sprintf("notation: %s.%s: %s", t.Name(), f.Name, fmt.Sprintf(format, args...)))
	}
	for i := range t.NumField() {
		f := t.Field(i)
		tag, ok := f.Tag.Lookup("part")
		if !ok {
			continue
		}
		switch {
		case tag == ",line":
			if p.line >= 0 {
				fail(f, "a second \",line\" field")
			}
			if f.Type.Kind() != reflect.Int {
				fail(f, "a line field is an int, not %s", f.Type)
			}
			p.line = i
		case tag == ",value" || tag == ",text":
			slot := &p.value
			if tag == ",text" {
				slot = &p.text
			}
			if *slot >= 0 {
				fail(f, "a second %q field", tag)
			}
			if !decodable(f.Type) {
				fail(f, "%s does not decode from text", f.Type)
			}
			*slot = i
		case strings.HasSuffix(tag, ".*"):
			prefix := strings.TrimSuffix(tag, ".*")
			if !utils.IsName(prefix) {
				fail(f, "%q is not a prefix name", prefix)
			}
			if f.Type.Kind() != reflect.Map || f.Type.Key().Kind() != reflect.String || !decodable(f.Type.Elem()) {
				fail(f, "a prefix field is a map from string to a type that decodes from text, not %s", f.Type)
			}
			if _, dup := p.prefixes[prefix]; dup {
				fail(f, "the prefix %q is tagged twice", prefix)
			}
			p.prefixes[prefix] = i
		default:
			if !utils.IsName(tag) {
				fail(f, "%q is not an option name", tag)
			}
			if !decodable(f.Type) {
				fail(f, "%s does not decode from text", f.Type)
			}
			if _, dup := p.options[tag]; dup {
				fail(f, "the option %q is tagged twice", tag)
			}
			p.options[tag] = i
		}
	}
	switch {
	case p.text >= 0 && (p.value >= 0 || len(p.options) > 0 || len(p.prefixes) > 0):
		panic(fmt.Sprintf("notation: %s: a text field takes the whole value, so the struct has no other tagged field", t.Name()))
	case p.text < 0 && p.value < 0:
		panic(fmt.Sprintf("notation: %s has neither a value nor a text field", t.Name()))
	}
	for prefix := range p.prefixes {
		if _, clash := p.options[prefix]; clash {
			panic(fmt.Sprintf("notation: %s: %q is both an option and a prefix", t.Name(), prefix))
		}
	}
	option := func(name string) bool { _, ok := p.options[name]; return ok }
	live := func(name string) bool { _, prefix := p.prefixes[name]; return prefix || option(name) }
	p.changes = indexChanges(t, changesOf(t), live, option, utils.IsName, nil)
	return p
}

var textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()

func decodable(t reflect.Type) bool {
	if reflect.PointerTo(t).Implements(textUnmarshaler) {
		return true
	}
	switch t.Kind() {
	case reflect.String, reflect.Bool, reflect.Int:
		return true
	case reflect.Slice:
		return t.Elem().Kind() == reflect.String
	case reflect.Pointer:
		return t.Elem().Kind() != reflect.Pointer && decodable(t.Elem())
	}
	return false
}

// declaration decodes a value and its options, and gives the warnings of the changes it met.
func (p *plan) declaration(a Annotation, s reflect.Value) (warns []*Error, err error) {
	fail := func(option string, err error) ([]*Error, error) {
		return warns, &Error{Key: a.Key, Line: a.Line, Option: option, Err: err}
	}
	words, err := splitWords(a.Value)
	if err != nil {
		return fail("", err)
	}
	first := len(words)
	for i := 1; i < len(words); i++ {
		if isOption(words[i]) {
			first = i
			break
		}
	}
	head := make([]string, first)
	for i, w := range words[:first] {
		if head[i], err = dequote(w); err != nil {
			return fail("", err)
		}
	}
	if err := setText(s.Field(p.value), strings.Join(head, " ")); err != nil {
		return fail("", err)
	}
	seen := map[string]string{} // the option read, and the name that wrote it
	for n, w := range words[first:] {
		if !isOption(w) {
			return fail("", utils.Refuse(ErrSyntax, "%q follows an option, so it must be name=value too", w))
		}
		written, raw, _ := strings.Cut(w, "=")
		name := written
		if c, ok := p.changes.name(written); ok && c.DeprecatedIn != "" {
			if c.retired() {
				return fail(written, c.refusal())
			}
			if c.New != "" {
				name = c.New
			}
			warns = append(warns, warning(a, written, "%s", c.warning()))
		}
		if by, dup := seen[name]; dup {
			if by == written {
				return fail(written, utils.Refuse(ErrOption, "%s= is written twice", written))
			}
			return fail(written, utils.Refuse(ErrOption, "%s= and %s= are the same option, so a line takes one of them", by, written))
		}
		seen[name] = written
		if raw == "" || raw == "''" || raw == `""` {
			return fail(written, utils.Refuse(ErrOption, "%s= has no value", written))
		}
		i, known := p.options[name]
		list := known && isList(s.Field(i).Type())
		var values []string
		if list {
			if strings.HasSuffix(raw, ",") && first+n+1 < len(words) {
				return fail(written, utils.Refuse(ErrValue, "%s= has a blank after a comma; a list is written with none", written))
			}
			values = listEntries(raw)
		} else {
			text, err := unquote(raw)
			if err != nil {
				return fail(written, err)
			}
			values = []string{text}
		}
		if known {
			used, err := p.changes.value(name, values)
			for _, c := range used {
				warns = append(warns, warning(a, name, "%s", c.warning()))
			}
			if err != nil {
				return fail(written, err)
			}
		}
		if list {
			if err := setList(s.Field(i), values); err != nil {
				return fail(written, fmt.Errorf("%s=: %w", name, err))
			}
		} else if err := p.setOption(s, name, values[0]); err != nil {
			return fail(written, err)
		}
	}
	return warns, nil
}

func (p *plan) setOption(s reflect.Value, name, text string) error {
	if prefix, key, dotted := strings.Cut(name, "."); dotted {
		i, ok := p.prefixes[prefix]
		if !ok {
			return p.unknown(name)
		}
		m := s.Field(i)
		if m.IsNil() {
			m.Set(reflect.MakeMap(m.Type()))
		}
		elem := reflect.New(m.Type().Elem()).Elem()
		if err := setText(elem, text); err != nil {
			return fmt.Errorf("%s=: %w", name, err)
		}
		m.SetMapIndex(reflect.ValueOf(key).Convert(m.Type().Key()), elem)
		return nil
	}
	i, ok := p.options[name]
	if !ok {
		return p.unknown(name)
	}
	if err := setText(s.Field(i), text); err != nil {
		return fmt.Errorf("%s=: %w", name, err)
	}
	return nil
}

func (p *plan) unknown(name string) error {
	var valid []string
	for n := range p.options {
		valid = append(valid, n+"=")
	}
	for prefix := range p.prefixes {
		valid = append(valid, prefix+".NAME=")
	}
	if len(valid) == 0 {
		return utils.Accepting(utils.Refuse(ErrOption, "unknown option %s=", name), "; this header takes no options")
	}
	slices.Sort(valid)
	return utils.Accepting(utils.Refuse(ErrOption, "unknown option %s=", name), "; valid options are "+strings.Join(valid, ", "))
}

// setText decodes text into v, which is addressable.
func setText(v reflect.Value, text string) error {
	if v.Kind() == reflect.Pointer {
		n := reflect.New(v.Type().Elem())
		if err := setText(n.Elem(), text); err != nil {
			return err
		}
		v.Set(n)
		return nil
	}
	if u, ok := v.Addr().Interface().(encoding.TextUnmarshaler); ok {
		return u.UnmarshalText([]byte(text))
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(text)
	case reflect.Bool:
		switch text {
		case "true":
			v.SetBool(true)
		case "false":
			v.SetBool(false)
		default:
			return utils.Refuse(ErrValue, "%q is not true or false", text)
		}
	case reflect.Int:
		n, err := strconv.Atoi(text)
		if err != nil {
			return utils.Refuse(ErrValue, "%q is not a whole number", text)
		}
		v.SetInt(int64(n))
	case reflect.Slice:
		return setList(v, strings.Split(text, ","))
	}
	return nil
}

// listUnmarshaler is a type that reads a list from its entries, so a comma inside a quoted entry stays in it.
type listUnmarshaler interface{ UnmarshalList(entries []string) error }

// isList reports whether an option read into a field of type t takes a list.
func isList(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if reflect.PointerTo(t).Implements(reflect.TypeFor[listUnmarshaler]()) {
		return true
	}
	return t.Kind() == reflect.Slice && !reflect.PointerTo(t).Implements(textUnmarshaler)
}

// setList decodes the entries of a list into v, which is addressable.
func setList(v reflect.Value, entries []string) error {
	if v.Kind() == reflect.Pointer {
		n := reflect.New(v.Type().Elem())
		if err := setList(n.Elem(), entries); err != nil {
			return err
		}
		v.Set(n)
		return nil
	}
	if u, ok := v.Addr().Interface().(listUnmarshaler); ok {
		return u.UnmarshalList(entries)
	}
	if slices.Contains(entries, "") {
		return utils.Refuse(ErrValue, "%q has an empty entry", strings.Join(entries, ","))
	}
	out := reflect.MakeSlice(v.Type(), len(entries), len(entries))
	for i, e := range entries {
		out.Index(i).SetString(e)
	}
	v.Set(out)
	return nil
}

// isOption reports whether word is shaped name=..., where name may be prefix.name.
func isOption(word string) bool {
	name, _, ok := strings.Cut(word, "=")
	if !ok {
		return false
	}
	if prefix, rest, dotted := strings.Cut(name, "."); dotted {
		return utils.IsName(prefix) && utils.IsName(rest)
	}
	return utils.IsName(name)
}
