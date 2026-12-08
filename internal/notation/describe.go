package notation

import (
	"cmp"
	"maps"
	"reflect"
	"slices"
)

// Header is one header of a header struct, as a reference lists it.
type Header struct {
	Key string // "#DEP"
	// Doc is the `doc:` tag of the header's field. A word between single quotes is text a file writes.
	Doc     string
	Value   string // the `doc:` tag of the word before the options, or ""
	Repeats bool   // whether a file may write more than one line of it
	Added   string // the release that added it, or "" when the tables record none
	Options []Option
}

// Option is one option of a header, or one prefix of options.
type Option struct {
	Name  string // as a line writes it, without the "=": "min", or "slot.<name>"
	Takes string // "text", "true or false", "whole number" or "list"
	Doc   string // the `doc:` tag of the option's field
	Added string
}

// Describe lists every header the header struct v reads, in field order, each with its options in field order.
func Describe(v any) []Header {
	t := reflect.TypeOf(v)
	hp := headerPlanOf(t)
	out := make([]Header, 0, len(hp.keys))
	for _, key := range hp.keys {
		f := t.FieldByIndex(hp.fields[key])
		h := Header{
			Key:     key,
			Doc:     f.Tag.Get("doc"),
			Repeats: f.Type.Kind() == reflect.Slice,
			Added:   hp.changes.since[spelling{name: key}],
		}
		if p := declarationOf(t, hp, key); p != nil {
			elem := f.Type
			if h.Repeats {
				elem = elem.Elem()
			}
			if p.value >= 0 {
				h.Value = elem.Field(p.value).Tag.Get("doc")
			}
			h.Options = describeOptions(elem, p)
		}
		out = append(out, h)
	}
	return out
}

// describeOptions lists the options and the prefixes of declaration struct t, in field order.
func describeOptions(t reflect.Type, p *plan) []Option {
	fields := map[int]Option{}
	add := func(name, written string, i int, value reflect.Type) {
		fields[i] = Option{Name: written, Takes: takes(value), Doc: t.Field(i).Tag.Get("doc"), Added: p.changes.since[spelling{name: name}]}
	}
	for name, i := range p.options {
		add(name, name, i, t.Field(i).Type)
	}
	for prefix, i := range p.prefixes {
		add(prefix, prefix+".<name>", i, t.Field(i).Type.Elem())
	}
	var out []Option
	for _, i := range slices.SortedFunc(maps.Keys(fields), cmp.Compare[int]) {
		out = append(out, fields[i])
	}
	return out
}

// takes words what an option read into a field of type t is written as.
func takes(t reflect.Type) string {
	if isList(t) {
		return "list"
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if !reflect.PointerTo(t).Implements(textUnmarshaler) {
		switch t.Kind() {
		case reflect.Bool:
			return "true or false"
		case reflect.Int:
			return "whole number"
		}
	}
	return "text"
}
