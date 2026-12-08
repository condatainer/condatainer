package notation

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// Old is a deprecated or retired spelling that a header block writes.
type Old struct {
	Key     string // the header as written
	Line    int    // the line the header starts on
	Message string // what became of the spelling
	Retired bool   // the client refuses the spelling
	edit    *edit  // nil when Rename cannot write a new spelling
}

// edit replaces columns from to to of a line, both 0-based.
type edit struct {
	line, from, to int
	with           string
}

func oldOf(h Layout, c Change) Old {
	o := Old{Key: h.Key, Line: h.First + 1, Retired: c.retired()}
	switch {
	case o.Retired:
		o.Message = c.refusal().Error()
	case c.RetiredIn != "":
		o.Message = fmt.Sprintf("%s (retired in %s)", c.warning(), c.RetiredIn)
	default:
		o.Message = c.warning()
	}
	return o
}

// OldSpellings lists each deprecated or retired header, option and value that text's header block writes, in the order written.
//   - v is the header struct the file is read into.
//   - A line that does not read gives what can be told from it. Reading the file reports its problems.
//   - Rename leaves a spelling with no new name, and one broken across two lines.
func OldSpellings(text []byte, v any) []Old {
	t := reflect.TypeOf(v)
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	hp := headerPlanOf(t)
	var out []Old
	for _, h := range Layouts(strings.Split(string(text), "\n")) {
		key := h.Key
		if c, ok := hp.changes.name(key); ok && c.DeprecatedIn != "" {
			o := oldOf(h, c)
			if c.New != "" {
				colon := len(h.Lead) - 1
				o.edit = &edit{h.First, colon - len(key), colon, c.New}
				key = c.New
			}
			out = append(out, o)
		}
		path, ok := hp.fields[key]
		if !ok || h.Err != nil {
			continue
		}
		value, _ := splitNote(h.Rest)
		start := strings.Index(h.Rest, value)
		// found records the spelling at value[at:at+n], which with replaces.
		found := func(c Change, at, n int, with string) {
			o := oldOf(h, c)
			if line, col, ok := h.locate(start+at, n); ok && c.New != "" {
				o.edit = &edit{line, col, col + n, with}
			}
			out = append(out, o)
		}
		if hp.text[key] {
			if c, ok := hp.changes.headerValue(key, value); ok && c.DeprecatedIn != "" {
				found(c, 0, len(value), c.New)
			}
			continue
		}
		f := t.FieldByIndex(path).Type
		if f.Kind() == reflect.Slice {
			f = f.Elem()
		}
		planOf(f).oldSpellings(f, value, found)
	}
	return out
}

// oldSpellings gives found each old option and value that value, a declaration read into t, writes.
func (p *plan) oldSpellings(t reflect.Type, value string, found func(c Change, at, n int, with string)) {
	words, err := splitWords(value)
	if err != nil {
		return
	}
	end := 0
	for i, w := range words {
		at := end + strings.Index(value[end:], w)
		end = at + len(w)
		if i == 0 || !isOption(w) {
			continue
		}
		written, raw, _ := strings.Cut(w, "=")
		name := written
		if c, ok := p.changes.name(written); ok && c.DeprecatedIn != "" {
			found(c, at, len(written), c.New)
			if c.New != "" {
				name = c.New
			}
		}
		field, ok := p.options[name]
		if !ok {
			continue
		}
		entries := []string{raw}
		if isList(t.Field(field).Type) {
			entries = rawEntries(raw)
		}
		from := at + len(written) + 1
		for _, entry := range entries {
			if c, ok := p.changes.entries[spelling{name, entryText(entry)}]; ok && c.DeprecatedIn != "" {
				found(c, from, len(entry), requote(entry, c.New))
			}
			from += len(entry) + 1
		}
	}
}

// requote writes value where old stood: in the quotes of old, or in quotes when value needs them.
func requote(old, value string) string {
	quote := ""
	switch {
	case isSpanStart(old):
		quote = old[:1]
	case strings.ContainsAny(value, " \t,") || strings.Contains(value, "##") || isSpanStart(value):
		quote = "'"
	}
	if quote == "" {
		return value
	}
	return quote + strings.ReplaceAll(value, quote, quote+quote) + quote
}

// Rename is text with each spelling of olds that it can rewrite written as its new one. olds are from OldSpellings of this text.
// Everything else is kept as written.
func Rename(text []byte, olds []Old) []byte {
	var edits []edit
	for _, o := range olds {
		if o.edit != nil {
			edits = append(edits, *o.edit)
		}
	}
	// From the end of a line, so an edit does not move the columns of the next one.
	slices.SortFunc(edits, func(a, b edit) int {
		return cmp.Or(cmp.Compare(a.line, b.line), cmp.Compare(b.from, a.from))
	})
	lines := strings.Split(string(text), "\n")
	for _, e := range edits {
		lines[e.line] = lines[e.line][:e.from] + e.with + lines[e.line][e.to:]
	}
	return []byte(strings.Join(lines, "\n"))
}
