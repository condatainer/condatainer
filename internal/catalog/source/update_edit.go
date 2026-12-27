package source

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/utils"
)

// safeValue is what a version from an upstream may hold, `..` aside, which marks a range. It is written into a script that runs.
var safeValue = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+~-]{0,127}$`)

// DefaultMaxNew is how many versions a line may add at once when UpdateOptions says nothing.
const DefaultMaxNew = 10

// maxGone is how many values a source may drop at once before its line is refused.
const maxGone = 3

// listed is one entry of a list: its version, and the text that writes it.
type listed struct{ value, written string }

// list is the values= of a #PH: or #PARAM:, or the choices= of a #SLOT:.
type list struct {
	line    int    // the line of its header
	option  string // values or choices
	entries []listed
	open    bool   // it ends in *
	ranged  bool   // it is written with a range
	module  string // the module a slot's entries are releases of, "" for a plain value list
	def     string // the version default= names, "" when the line has none
	sort    notation.Sort
}

// readList is the list that target names, in a file whose text declares doc.
func readList(text []byte, target updateTarget, doc declared) (list, error) {
	l := list{option: "values"}
	switch target.kind {
	case "ph":
		l.line, l.sort = doc.axes[target.name][0].Line, doc.axes[target.name][0].Sort
	case "param":
		i := slices.IndexFunc(doc.params, func(p helperscript.Param) bool { return p.Name == target.name })
		l.line, l.sort = doc.params[i].Line, doc.params[i].Sort
	case "slot":
		i := slices.IndexFunc(doc.slots, func(d mount.Decl) bool { return d.Name == target.name })
		l.line, l.sort, l.option = doc.slots[i].Line, doc.slots[i].Sort, "choices"
	}
	raw, ok := notation.Word(text, l.line, l.option)
	if !ok {
		return l, fmt.Errorf("%s= cannot be found on line %d", l.option, l.line)
	}
	if strings.ContainsAny(raw, `'"`) {
		return l, fmt.Errorf("%s= is written with quotes, so it cannot be updated", l.option)
	}
	entries := strings.Split(raw, ",")
	if n := len(entries); entries[n-1] == "*" {
		l.open, entries = true, entries[:n-1]
	}
	def, _ := notation.Word(text, l.line, "default")
	def = strings.Trim(def, `'"`)
	if target.kind != "slot" {
		for _, entry := range entries {
			var values notation.Values
			if err := values.UnmarshalList([]string{entry}); err != nil {
				return l, err
			}
			l.ranged = l.ranged || len(values.Entries) > 1
			for _, v := range values.Entries {
				l.entries = append(l.entries, listed{value: v, written: v})
			}
		}
		l.def = def
		return l, nil
	}
	for _, entry := range entries {
		short, overlay, named := strings.Cut(entry, "=")
		if !named {
			overlay = entry
		}
		dep, err := module.ParseDep(overlay)
		if err != nil {
			return l, err
		}
		l.module = dep.Name
		l.entries = append(l.entries, listed{value: dep.Version, written: entry})
		if def != "" && (def == overlay || named && def == short) {
			l.def = dep.Version
		}
	}
	return l, nil
}

// write is the word the list is written as, with entries in the order its sort= says.
func (l list) write(entries []listed) string {
	slices.SortStableFunc(entries, func(a, b listed) int {
		c := utils.CompareVersions(a.value, b.value)
		if l.sort == notation.SortDown {
			return -c
		}
		return c
	})
	var words []string
	if l.ranged {
		words = ranges(entries)
	} else {
		for _, e := range entries {
			words = append(words, e.written)
		}
	}
	if l.open {
		words = append(words, "*")
	}
	return strings.Join(words, ",")
}

// ranges writes each run of three or more whole numbers that count by one as first..last.
func ranges(entries []listed) []string {
	number := func(i int) (int, bool) {
		n, err := strconv.Atoi(entries[i].value)
		return n, err == nil && strconv.Itoa(n) == entries[i].value
	}
	var out []string
	for i := 0; i < len(entries); {
		end := i
		step := 0
		for end+1 < len(entries) {
			a, okA := number(end)
			b, okB := number(end + 1)
			if !okA || !okB || (b-a != 1 && a-b != 1) || (step != 0 && b-a != step) {
				break
			}
			step = b - a
			end++
		}
		if end-i >= 2 {
			out = append(out, entries[i].value+".."+entries[end].value)
		} else {
			for _, e := range entries[i : end+1] {
				out = append(out, e.written)
			}
		}
		i = end + 1
	}
	return out
}

// listChange is how a list differs from what its source gives.
type listChange struct {
	keep  []listed
	fresh []string // to add
	gone  []string // removed: the source no longer gives them
	cut   []string // removed: min=, max= or keep= excludes them
}

// listRule is what decides the change of a list.
type listRule struct {
	min, max  string
	latest    bool // mode=latest: the source reports only the current value
	ownSource bool // source=dep: the values come from the source's own recipes
	keep      int  // how many of the newest versions the list holds, 0 for all
	maxNew    int  // how many values may be added at once, 0 for any number
}

// compare is the change that makes l follow a source that gives values, of which withdrawn are not to be added.
func (l list) compare(values []string, withdrawn map[string]bool, rule listRule) (listChange, error) {
	in := module.Dep{Min: rule.min, Max: rule.max}.Satisfies
	given := map[string]bool{}
	var usable []string
	for _, v := range values {
		if given[v] {
			continue
		}
		// A listed value the source gives is kept whatever it holds. Only a new one must be safe to write.
		given[v] = true
		if in(v) && safeValue.MatchString(v) && !strings.Contains(v, "..") {
			usable = append(usable, v)
		}
	}
	var change listChange
	if len(usable) == 0 {
		return change, fmt.Errorf("the source gives no version that matches, so nothing is changed")
	}
	have := map[string]bool{}
	for _, e := range l.entries {
		have[e.value] = true
		switch {
		case !in(e.value):
			change.cut = append(change.cut, e.value)
		case !given[e.value] && !rule.latest:
			change.gone = append(change.gone, e.value)
		default:
			change.keep = append(change.keep, e)
		}
	}
	// A broken regex=, a bad reply or a #DEP: written wrongly looks like many versions removed at once.
	// The source's own recipes may drop any number, as long as one listed value is left.
	if n := len(change.gone); n > 0 {
		switch {
		case n == len(l.entries)-len(change.cut):
			return change, fmt.Errorf("none of the listed values is among those the source gives, so nothing is changed")
		case n > maxGone && !rule.ownSource:
			return change, fmt.Errorf("%d listed values are gone from the source, more than %d, so nothing is changed: %s", n, maxGone, strings.Join(change.gone, ", "))
		}
	}
	for _, v := range usable {
		if !have[v] && !withdrawn[v] {
			change.fresh = append(change.fresh, v)
		}
	}
	// A version too old for keep= is never added. The listed ones stay until the downloads have answered.
	all := slices.Clone(change.keep)
	for _, v := range change.fresh {
		all = append(all, listed{value: v})
	}
	_, old := newestOf(all, rule.keep)
	change.fresh = slices.DeleteFunc(change.fresh, func(v string) bool { return slices.Contains(old, v) })
	return change, suspicious(l.values(), change.fresh, rule.maxNew)
}

func (l list) values() []string {
	out := make([]string, len(l.entries))
	for i, e := range l.entries {
		out[i] = e.value
	}
	return out
}

// suspicious refuses new values that do not look like releases beside the ones listed.
// More than maxNew of them, or than are listed when that is more, are refused. A maxNew of 0 is no limit.
func suspicious(have, fresh []string, maxNew int) error {
	if limit := max(maxNew, len(have)); maxNew > 0 && len(fresh) > limit {
		return fmt.Errorf("%d new values at once, more than %d, so nothing is changed", len(fresh), limit)
	}
	digit := func(v string) bool { return strings.ContainsAny(v, "0123456789") }
	if len(have) == 0 {
		return nil
	}
	if !slices.ContainsFunc(have, func(v string) bool { return !digit(v) }) {
		if i := slices.IndexFunc(fresh, func(v string) bool { return !digit(v) }); i >= 0 {
			return fmt.Errorf("%s has no version number in it, so nothing is changed", fresh[i])
		}
	}
	highest := 0
	for _, v := range have {
		n, err := strconv.Atoi(v)
		if err != nil {
			return nil
		}
		highest = max(highest, n)
	}
	for _, v := range fresh {
		if n, err := strconv.Atoi(v); err == nil && n > 2*highest && n > highest+100 {
			return fmt.Errorf("%s is far above the highest listed value %d, so nothing is changed", v, highest)
		}
	}
	return nil
}

// newest is the highest of values in version order, or "".
func newest(values []string) string {
	out := ""
	for _, v := range values {
		if out == "" || utils.CompareVersions(v, out) > 0 {
			out = v
		}
	}
	return out
}

// newestOf splits entries into the n newest, in the order given, and the values of the rest. An n of 0 keeps all.
func newestOf(entries []listed, n int) (kept []listed, old []string) {
	if n == 0 || len(entries) <= n {
		return entries, nil
	}
	sorted := slices.Clone(entries)
	slices.SortStableFunc(sorted, func(a, b listed) int { return utils.CompareVersions(b.value, a.value) })
	for _, e := range sorted[n:] {
		old = append(old, e.value)
	}
	for _, e := range entries {
		if !slices.Contains(old, e.value) {
			kept = append(kept, e)
		}
	}
	return kept, old
}

// newDefault is the version default= is to name after the list became entries, or "" to leave it.
//   - With update it is the newest value. Without, a removed default moves to the nearest older value, else the nearest newer one.
func (l list) newDefault(entries []listed, update bool) string {
	values := make([]string, len(entries))
	for i, e := range entries {
		values[i] = e.value
	}
	if update {
		if top := newest(values); top != l.def {
			return top
		}
		return ""
	}
	if l.def == "" || slices.Contains(values, l.def) {
		return ""
	}
	var older, newer []string
	for _, v := range values {
		if utils.CompareVersions(v, l.def) < 0 {
			older = append(older, v)
		} else {
			newer = append(newer, v)
		}
	}
	if len(older) > 0 {
		return newest(older)
	}
	slices.SortFunc(newer, utils.CompareVersions)
	return newer[0]
}

// entry is how the list writes a new value.
func (l list) entry(v string) listed {
	if l.module != "" {
		return listed{value: v, written: l.module + "/" + v}
	}
	return listed{value: v, written: v}
}

// depLine finds the one #DEP: of text that names name, and returns it with the line it starts on.
func depLine(text []byte, name string) (module.Dep, int, error) {
	for _, a := range notation.Scan(text) {
		if a.Key != "#DEP" {
			continue
		}
		word, ok := notation.Word(text, a.Line, "")
		if !ok {
			continue
		}
		dep, err := module.ParseDep(word)
		if err != nil || dep.Name != name {
			continue
		}
		dep.Min, _ = notation.Word(text, a.Line, "min")
		dep.Max, _ = notation.Word(text, a.Line, "max")
		return dep, a.Line, nil
	}
	return module.Dep{}, 0, fmt.Errorf("no #DEP: names %s", name)
}

// depRewrite is the change that moves the version or max= of the #DEP: that target names to the newest of values, and says what it writes.
// A nil rewrite is nothing to change.
func depRewrite(text []byte, target updateTarget, values []string, min, max string) (*notation.Rewrite, string, error) {
	dep, line, err := depLine(text, target.name)
	if err != nil {
		return nil, "", err
	}
	in := module.Dep{Min: min, Max: max}.Satisfies
	family := module.Dep{}
	if target.field == "max" {
		family.Version = dep.Version // a ceiling outside the version's family admits nothing
	}
	var usable []string
	for _, v := range values {
		if safeValue.MatchString(v) && in(v) && family.Satisfies(v) {
			usable = append(usable, v)
		}
	}
	top := newest(usable)
	if top == "" {
		return nil, "", fmt.Errorf("the source gives no version that matches, so nothing is changed")
	}
	current := dep.Version
	if target.field == "max" {
		current = dep.Max
	}
	if current == top {
		return nil, "", nil
	}
	if current != "" {
		if utils.CompareVersions(top, current) < 0 {
			return nil, "", fmt.Errorf("the newest version %s is older than %s, so nothing is changed", top, current)
		}
		if err := suspicious([]string{current}, []string{top}, 0); err != nil {
			return nil, "", err
		}
	}
	if target.field == "max" {
		return &notation.Rewrite{Line: line, Option: "max", Value: top, After: "min"}, "max=" + top, nil
	}
	word, _ := notation.Word(text, line, "")
	if i := strings.LastIndexByte(word, '/'); i >= 0 && dep.Version != "" {
		word = word[:i]
	}
	word += "/" + top
	if written, err := module.ParseDep(word); err != nil || written.Name != target.name {
		return nil, "", fmt.Errorf("write the #DEP: as name/version to update it")
	}
	return &notation.Rewrite{Line: line, Value: word}, word, nil
}
