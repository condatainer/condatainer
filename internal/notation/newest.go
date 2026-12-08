package notation

import (
	"reflect"
	"strings"

	"github.com/condatainer/condatainer/internal/utils"
)

// NewestAddition is the latest release that added something text's header block writes, or "" when nothing it writes has an entry for that.
//   - v is the header struct the file is read into.
//   - skipsHeaders is a kind whose older client skips a header it does not know. A new header then counts for nothing, its options included.
//   - The new name of a renamed header counts, since an older client read the old one.
//   - A line that does not read counts what can be told from it. Reading the file reports its problems.
func NewestAddition(text []byte, v any, skipsHeaders bool) string {
	t := reflect.TypeOf(v)
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	hp := headerPlanOf(t)
	newest := ""
	note := func(release string) {
		if release != "" && (newest == "" || utils.CompareVersions(release, newest) > 0) {
			newest = release
		}
	}
	for _, a := range Scan(text) {
		key := a.Key
		if skipsHeaders && hp.changes.skippable(key) {
			continue
		}
		note(hp.changes.since[spelling{name: key}])
		if c, ok := hp.changes.name(key); ok && c.New != "" {
			key = c.New
		}
		path, ok := hp.fields[key]
		if !ok || a.Err != nil {
			continue
		}
		if hp.text[key] {
			if at := hp.changes.at(key, a.Value); at.value != "" {
				note(hp.changes.since[at])
			}
			continue
		}
		f := t.FieldByIndex(path).Type
		if f.Kind() == reflect.Slice {
			f = f.Elem()
		}
		planOf(f).additions(f, a.Value, note)
	}
	return newest
}

// additions gives note the release of each option and value that value, a declaration read into t, writes.
func (p *plan) additions(t reflect.Type, value string, note func(string)) {
	words, err := splitWords(value)
	if err != nil || len(words) == 0 {
		return
	}
	for _, w := range words[1:] {
		if !isOption(w) {
			continue
		}
		name, raw, _ := strings.Cut(w, "=")
		if prefix, _, dotted := strings.Cut(name, "."); dotted {
			note(p.changes.since[spelling{name: prefix}])
			continue
		}
		note(p.changes.since[spelling{name: name}])
		if c, ok := p.changes.name(name); ok && c.New != "" {
			name = c.New
		}
		if i, ok := p.options[name]; ok {
			var values []string
			if isList(t.Field(i).Type) {
				values = listEntries(raw)
			} else if text, err := unquote(raw); err == nil {
				values = []string{text}
			}
			for _, v := range values {
				note(p.changes.since[spelling{name, v}])
			}
		}
	}
}

// AddedHeader is a header line a client older than Release can do without.
type AddedHeader struct {
	Key     string
	Line    int
	Release string
}

// AddedHeaders lists each line of text's header block whose key was added in a release and replaces no other.
func AddedHeaders(text []byte, v any) []AddedHeader {
	t := reflect.TypeOf(v)
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	changes := headerPlanOf(t).changes
	var out []AddedHeader
	for _, a := range Scan(text) {
		if changes.skippable(a.Key) {
			out = append(out, AddedHeader{Key: a.Key, Line: a.Line, Release: changes.since[spelling{name: a.Key}]})
		}
	}
	return out
}
