package notation

import (
	"encoding"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/condatainer/condatainer/internal/utils"
)

// DecodeHeader fills dst, a pointer to a struct, from every header line of text's header block. Each field names the key it reads with `key:"#KEY"`.
//   - A struct embedded by value with no tag is a part: its fields read their keys as the struct's own do. A part embeds no part.
//   - A string field reads a text header, as Text does. A field whose type has UnmarshalText reads the text header through it, as Flag does. A struct field reads a line through Decode.
//   - A slice of either reads every line of its key, in the order written. Any other field reads one line, and a second line of its key is refused, naming the first.
//   - A key with no field is refused, unless pass names it: a header another reader of the same file reads.
//   - Every line is read, and every problem is returned, joined.
//
// DecodeHeader panics when dst is not a pointer to a struct, when a field is not one of these types, when an embedded field is not a part, or when two fields claim one key.
func DecodeHeader(text []byte, dst any, pass ...string) error {
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Pointer || rv.IsNil() || rv.Elem().Kind() != reflect.Struct {
		panic(fmt.Sprintf("notation: DecodeHeader needs a pointer to a struct, not %T", dst))
	}
	hp := headerPlanOf(rv.Elem().Type())
	s := rv.Elem()
	var errs []error
	first := map[string]int{}
	for _, a := range Scan(text) {
		path, ok := hp.fields[a.Key]
		if !ok {
			if !slices.Contains(pass, a.Key) {
				errs = append(errs, &Error{Key: a.Key, Line: a.Line, Err: utils.Accepting(utils.Refuse(ErrHeader, "it is not read here"), "; the headers read are "+strings.Join(hp.keys, ", "))})
			}
			continue
		}
		f := s.FieldByIndex(path)
		if f.Kind() != reflect.Slice {
			if line, dup := first[a.Key]; dup {
				errs = append(errs, &Error{Key: a.Key, Line: a.Line, Err: utils.Refuse(ErrHeader, "it is written on line %d too, and takes one line", line)})
				continue
			}
			first[a.Key] = a.Line
			if err := decodeInto(a, f); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		elem := reflect.New(f.Type().Elem()).Elem()
		if err := decodeInto(a, elem); err != nil {
			errs = append(errs, err)
			continue
		}
		f.Set(reflect.Append(f, elem))
	}
	return errors.Join(errs...)
}

// Keys lists the keys a struct for DecodeHeader reads, in field order, with a part's keys where the part sits.
func Keys(v any) []string {
	t := reflect.TypeOf(v)
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return slices.Clone(headerPlanOf(t).keys)
}

// decodeInto reads annotation a into v, a string or a struct.
func decodeInto(a Annotation, v reflect.Value) error {
	if u, ok := v.Addr().Interface().(encoding.TextUnmarshaler); ok {
		text, err := Text(a)
		if err != nil {
			return err
		}
		if err := u.UnmarshalText([]byte(text)); err != nil {
			return &Error{Key: a.Key, Line: a.Line, Err: err}
		}
		return nil
	}
	if v.Kind() == reflect.String {
		text, err := Text(a)
		if err != nil {
			return err
		}
		v.SetString(text)
		return nil
	}
	return Decode(a, v.Addr().Interface())
}

// headerPlan is what a header struct's key tags say, read once for each type.
type headerPlan struct {
	fields map[string][]int // each key's field, as an index path through its part
	keys   []string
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
	p := &headerPlan{fields: map[string][]int{}}
	p.add(t, nil)
	return p
}

// add plans the key fields of t, a header struct or, under one, a part at index path at.
func (p *headerPlan) add(t reflect.Type, at []int) {
	for i := range t.NumField() {
		f := t.Field(i)
		key, tagged := f.Tag.Lookup("key")
		if f.Anonymous {
			switch {
			case at != nil:
				panic(fmt.Sprintf("notation: %s.%s: a part embeds no part", t.Name(), f.Name))
			case tagged:
				panic(fmt.Sprintf("notation: %s.%s: an embedded part has no key tag; its fields name their keys", t.Name(), f.Name))
			case f.Type.Kind() != reflect.Struct:
				panic(fmt.Sprintf("notation: %s.%s: an embedded field is a part, a struct embedded by value, not %s", t.Name(), f.Name, f.Type))
			}
			p.add(f.Type, []int{i})
			continue
		}
		if !tagged {
			continue
		}
		if !strings.HasPrefix(key, "#") || len(key) < 2 {
			panic(fmt.Sprintf("notation: %s.%s: %q is not a header key such as #DEP", t.Name(), f.Name, key))
		}
		if _, dup := p.fields[key]; dup {
			panic(fmt.Sprintf("notation: %s.%s: the key %s is tagged twice", t.Name(), f.Name, key))
		}
		elem := f.Type
		if elem.Kind() == reflect.Slice {
			elem = elem.Elem()
		}
		switch {
		case reflect.PointerTo(elem).Implements(textUnmarshaler):
		case elem.Kind() == reflect.String:
		case elem.Kind() == reflect.Struct:
			planOf(elem) // a struct its tags cannot describe panics here, not on the first file that uses it
		default:
			panic(fmt.Sprintf("notation: %s.%s: a header field is a string, a struct, a type with UnmarshalText, or a slice of one, not %s", t.Name(), f.Name, f.Type))
		}
		p.fields[key] = append(slices.Clone(at), i)
		p.keys = append(p.keys, key)
	}
}
