package notation

import (
	"encoding"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/condatainer/condatainer/internal/lifecycle"
	"github.com/condatainer/condatainer/internal/utils"
)

// DecodeHeader fills dst, a pointer to a struct, from every header line of text's header block. Each field names the key it reads with `key:"#KEY"`.
//   - A struct embedded by value with no key tag is a part: its fields read their keys as the struct's own do. A part embeds no part.
//   - A part tagged `notation:"ignore"` holds the headers of another reader: their lines are accepted, and nothing is decoded into it.
//   - A string field reads a text header, as Text does. A field whose type has UnmarshalText reads the text header through it, as Flag does. A struct field reads a line through Decode.
//   - A slice of either reads every line of its key, in the order written. Any other field reads one line, and a second line of its key is refused, naming the first.
//   - A key with no field is refused as NotAHeader says, unless pass names it, for a reader that reports it another way.
//   - The kind of file is what the struct's FileKind method returns, if it has one.
//   - Every line is read, and every problem is returned, joined.
//   - The struct's declared Changes apply to its keys, and to the values of its text headers, as Decode applies them to options. A retired one is a problem that matches ErrRetired.
//   - The warnings are returned beside the problems, and a line that has one is still read.
//
// DecodeHeader panics when dst is not a pointer to a struct, when a field is not one of these types, when an embedded field is not a part, when a notation tag is anything but "ignore" on a part, when two fields claim one key, or when its changes break the rules of Decode.
func DecodeHeader(text []byte, dst any, pass ...string) (warnings []*Error, err error) {
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Pointer || rv.IsNil() || rv.Elem().Kind() != reflect.Struct {
		panic(fmt.Sprintf("notation: DecodeHeader needs a pointer to a struct, not %T", dst))
	}
	hp := headerPlanOf(rv.Elem().Type())
	s := rv.Elem()
	var errs []error
	first := map[string]int{}
	for _, a := range Scan(text) {
		key := a.Key
		if c, ok := hp.changes.name(key); ok && c.DeprecatedIn != "" {
			if c.retired() {
				errs = append(errs, &Error{Key: a.Key, Line: a.Line, Err: retiredHeader{c.refusal()}})
				continue
			}
			if c.New != "" {
				key = c.New
			}
			warnings = append(warnings, deprecated(a, "", c))
		}
		path, ok := hp.fields[key]
		if !ok {
			if !slices.Contains(hp.known, key) && !slices.Contains(pass, a.Key) {
				errs = append(errs, &Error{Key: a.Key, Line: a.Line, Err: utils.Refuse(ErrHeader, "%s", NotAHeader(kindOf(dst)))})
			}
			continue
		}
		if hp.text[key] && a.Err == nil {
			if c, ok := hp.changes.headerValue(key, a.Value); ok && c.DeprecatedIn != "" {
				if c.retired() {
					errs = append(errs, &Error{Key: a.Key, Line: a.Line, Err: c.refusal()})
					continue
				}
				if c.New != "" {
					a.Value = c.New
				}
				warnings = append(warnings, deprecated(a, "", c))
			}
		}
		f := s.FieldByIndex(path)
		if f.Kind() != reflect.Slice {
			if line, dup := first[key]; dup {
				errs = append(errs, &Error{Key: a.Key, Line: a.Line, Err: utils.Refuse(ErrHeader, "it is written on line %d too, and takes one line", line)})
				continue
			}
			first[key] = a.Line
			warns, err := decodeInto(a, f)
			warnings = append(warnings, warns...)
			if err != nil {
				errs = append(errs, err)
			}
			continue
		}
		elem := reflect.New(f.Type().Elem()).Elem()
		warns, err := decodeInto(a, elem)
		warnings = append(warnings, warns...)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		f.Set(reflect.Append(f, elem))
	}
	return warnings, errors.Join(errs...)
}

// NotAHeader is what is wrong with a key that a file of kind, such as "build recipe", does not read. It names the client's release when that is known.
func NotAHeader(kind string) string {
	out := "is not a header read here"
	if kind != "" {
		out = "is not a " + kind + " header"
	}
	if lifecycle.Client != "" {
		out += " in CondaTainer " + lifecycle.Client
	}
	return out
}

// kindOf is the kind of file the header struct v reads, or "" when it does not say.
func kindOf(v any) string {
	if k, ok := v.(interface{ FileKind() string }); ok {
		return k.FileKind()
	}
	return ""
}

// Keys lists the keys a struct for DecodeHeader accepts, ignored ones included, in field order, with a part's keys where the part sits.
func Keys(v any) []string {
	t := reflect.TypeOf(v)
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return slices.Clone(headerPlanOf(t).known)
}

// decodeInto reads annotation a into v, a string or a struct.
func decodeInto(a Annotation, v reflect.Value) ([]*Error, error) {
	if u, ok := v.Addr().Interface().(encoding.TextUnmarshaler); ok {
		text, err := Text(a)
		if err != nil {
			return nil, err
		}
		if err := u.UnmarshalText([]byte(text)); err != nil {
			return nil, &Error{Key: a.Key, Line: a.Line, Err: err}
		}
		return nil, nil
	}
	if v.Kind() == reflect.String {
		text, err := Text(a)
		if err != nil {
			return nil, err
		}
		v.SetString(text)
		return nil, nil
	}
	return Decode(a, v.Addr().Interface())
}

// headerPlan is what a header struct's key tags say, read once for each type.
type headerPlan struct {
	fields  map[string][]int // each key's field, as an index path through its part
	keys    []string         // the keys of fields, in field order
	known   []string         // keys and the ignored ones, in field order
	text    map[string]bool  // the keys read as text
	changes *changeSet
}

var headerPlans sync.Map

func headerPlanOf(t reflect.Type) *headerPlan {
	if p, ok := headerPlans.Load(t); ok {
		return p.(*headerPlan)
	}
	p, _ := headerPlans.LoadOrStore(t, buildHeaderPlan(t))
	return p.(*headerPlan)
}

func buildHeaderPlan(t reflect.Type) *headerPlan {
	p := &headerPlan{fields: map[string][]int{}, text: map[string]bool{}}
	p.add(t, nil, false)
	live := func(key string) bool { _, ok := p.fields[key]; return ok }
	isKey := func(key string) bool { return len(key) > 1 && key[0] == '#' && utils.IsName(key[1:]) }
	p.changes = indexChanges(t, changesOf(t), live, live, isKey, func(key string) bool { return p.text[key] })
	return p
}

// add plans the key fields of t, a header struct or, under one, a part at index path at. The keys of an ignored part are only known.
func (p *headerPlan) add(t reflect.Type, at []int, ignored bool) {
	for i := range t.NumField() {
		f := t.Field(i)
		key, tagged := f.Tag.Lookup("key")
		mode, moded := f.Tag.Lookup("notation")
		if moded && (!f.Anonymous || mode != "ignore") {
			panic(fmt.Sprintf("notation: %s.%s: a notation tag is \"ignore\", on an embedded part", t.Name(), f.Name))
		}
		if f.Anonymous {
			switch {
			case at != nil:
				panic(fmt.Sprintf("notation: %s.%s: a part embeds no part", t.Name(), f.Name))
			case tagged:
				panic(fmt.Sprintf("notation: %s.%s: an embedded part has no key tag; its fields name their keys", t.Name(), f.Name))
			case f.Type.Kind() != reflect.Struct:
				panic(fmt.Sprintf("notation: %s.%s: an embedded field is a part, a struct embedded by value, not %s", t.Name(), f.Name, f.Type))
			}
			p.add(f.Type, []int{i}, moded)
			continue
		}
		if !tagged {
			continue
		}
		if !strings.HasPrefix(key, "#") || len(key) < 2 {
			panic(fmt.Sprintf("notation: %s.%s: %q is not a header key such as #DEP", t.Name(), f.Name, key))
		}
		if slices.Contains(p.known, key) {
			panic(fmt.Sprintf("notation: %s.%s: the key %s is tagged twice", t.Name(), f.Name, key))
		}
		elem := f.Type
		if elem.Kind() == reflect.Slice {
			elem = elem.Elem()
		}
		text := reflect.PointerTo(elem).Implements(textUnmarshaler) || elem.Kind() == reflect.String
		switch {
		case text:
		case elem.Kind() == reflect.Struct:
			planOf(elem) // a struct its tags cannot describe panics here, not on the first file that uses it
		default:
			panic(fmt.Sprintf("notation: %s.%s: a header field is a string, a struct, a type with UnmarshalText, or a slice of one, not %s", t.Name(), f.Name, f.Type))
		}
		p.known = append(p.known, key)
		if ignored {
			continue
		}
		if text {
			p.text[key] = true
		}
		p.fields[key] = append(slices.Clone(at), i)
		p.keys = append(p.keys, key)
	}
}
