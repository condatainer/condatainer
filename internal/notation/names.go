package notation

import (
	"fmt"
	"reflect"
	"slices"
)

// ChangesOf is the table of the declaration that header key of the header struct v reads, empty when it declares none.
func ChangesOf(v any, key string) Changes {
	t := reflect.TypeOf(v)
	path, ok := headerPlanOf(t).fields[key]
	if !ok {
		return nil
	}
	f := t.FieldByIndex(path).Type
	if f.Kind() == reflect.Slice {
		f = f.Elem()
	}
	return changesOf(f)
}

// Names lists what the header struct v reads, and the old names it accounts for, each sorted.
//   - A header is "#DEP". An option of its declaration is "#DEP min=", and a prefix of options "#MEM slot.*=".
//   - gone holds each header with an entry that is not read, and each such option in the same form.
func Names(v any) (live, gone []string) {
	t := reflect.TypeOf(v)
	hp := headerPlanOf(t)
	option := func(key, name string) string { return fmt.Sprintf("%s %s=", key, name) }
	for _, key := range hp.keys {
		live = append(live, key)
		f := t.FieldByIndex(hp.fields[key]).Type
		if f.Kind() == reflect.Slice {
			f = f.Elem()
		}
		if f.Kind() != reflect.Struct || reflect.PointerTo(f).Implements(textUnmarshaler) {
			continue
		}
		p := planOf(f)
		for name := range p.options {
			live = append(live, option(key, name))
		}
		for prefix := range p.prefixes {
			live = append(live, option(key, prefix+".*"))
		}
		for at := range p.changes.entries {
			_, read := p.options[at.name]
			if _, prefix := p.prefixes[at.name]; at.value == "" && !read && !prefix {
				gone = append(gone, option(key, at.name))
			}
		}
	}
	for at := range hp.changes.entries {
		if _, read := hp.fields[at.name]; !read {
			gone = append(gone, at.name)
		}
	}
	slices.Sort(live)
	slices.Sort(gone)
	return live, gone
}
