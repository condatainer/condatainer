package notation

import (
	"cmp"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/condatainer/condatainer/internal/lifecycle"
	"github.com/condatainer/condatainer/internal/utils"
)

// Changes is what a struct read before, and what is on its way out. A header struct names its headers, as "#DEP". A declaration struct names its options, as "min".
type Changes struct {
	Renamed    []Rename      // an old name that decodes into the field of a new one
	Deprecated []Deprecation // a name that still decodes and warns
	Retired    []Retirement  // a name that is refused with its message
	Values     []ValueRename // an old value of an option, read as a new one
}

// Rename is an old name that reads as New. DeprecatedIn is required.
type Rename struct {
	Old, New string
	lifecycle.Record
}

// Deprecation is a name that still works but should not be used. DeprecatedIn is required.
type Deprecation struct {
	Name, Message string
	lifecycle.Record
}

// Retirement is a name that no longer works. RetiredIn is required, and Message says what to write instead.
type Retirement struct {
	Name, Message string
	lifecycle.Record
}

// ValueRename is an old value of Option, read as New. DeprecatedIn is required.
type ValueRename struct {
	Option, Old, New string
	lifecycle.Record
}

// Table is the Changes declared for one struct.
type Table struct {
	Type    reflect.Type
	Changes Changes
}

var (
	changesMu sync.Mutex
	declared  = map[reflect.Type]Changes{}
)

// Declare registers the changes of struct T, and returns them. A struct is declared once, and before it is first decoded.
//   - Each entry's release must pass its record check, and carry the release its kind requires.
//   - Declare panics on a mistake of the code. A name that collides with a live one is found when T is first decoded.
func Declare[T any](c Changes) Changes {
	t := reflect.TypeFor[T]()
	if t.Kind() != reflect.Struct {
		panic(fmt.Sprintf("notation: Declare needs a struct, not %s", t))
	}
	check := func(what, name string, r lifecycle.Record, needDeprecated, needRetired bool) {
		switch {
		case name == "":
			panic(fmt.Sprintf("notation: %s: a %s has no name", t.Name(), what))
		case needDeprecated && r.DeprecatedIn == "":
			panic(fmt.Sprintf("notation: %s: %s %q has no DeprecatedIn", t.Name(), what, name))
		case needRetired && r.RetiredIn == "":
			panic(fmt.Sprintf("notation: %s: %s %q has no RetiredIn", t.Name(), what, name))
		}
		if err := r.Check(); err != nil {
			panic(fmt.Sprintf("notation: %s: %s %q: %v", t.Name(), what, name, err))
		}
	}
	for _, r := range c.Renamed {
		check("rename", r.Old, r.Record, true, false)
		if r.New == "" {
			panic(fmt.Sprintf("notation: %s: the rename of %q has no new name", t.Name(), r.Old))
		}
	}
	for _, d := range c.Deprecated {
		check("deprecation", d.Name, d.Record, true, false)
	}
	for _, r := range c.Retired {
		check("retirement", r.Name, r.Record, false, true)
		if r.Message == "" {
			panic(fmt.Sprintf("notation: %s: the retired %q has no message", t.Name(), r.Name))
		}
	}
	for _, v := range c.Values {
		check("value change", v.Option, v.Record, true, false)
		if v.Old == "" || v.New == "" || v.Old == v.New {
			panic(fmt.Sprintf("notation: %s: the value change of %q needs two different values", t.Name(), v.Option))
		}
	}
	changesMu.Lock()
	defer changesMu.Unlock()
	if _, dup := declared[t]; dup {
		panic(fmt.Sprintf("notation: the changes of %s are declared twice", t.Name()))
	}
	if _, built := plans.Load(t); built {
		panic(fmt.Sprintf("notation: the changes of %s are declared after it was decoded", t.Name()))
	}
	if _, built := headerPlans.Load(t); built {
		panic(fmt.Sprintf("notation: the changes of %s are declared after it was decoded", t.Name()))
	}
	declared[t] = c
	return c
}

// AllChanges lists every declared table, sorted by type name.
func AllChanges() []Table {
	changesMu.Lock()
	defer changesMu.Unlock()
	out := make([]Table, 0, len(declared))
	for t, c := range declared {
		out = append(out, Table{Type: t, Changes: c})
	}
	slices.SortFunc(out, func(a, b Table) int {
		return cmp.Or(cmp.Compare(a.Type.PkgPath(), b.Type.PkgPath()), cmp.Compare(a.Type.Name(), b.Type.Name()))
	})
	return out
}

func changesOf(t reflect.Type) Changes {
	changesMu.Lock()
	defer changesMu.Unlock()
	return declared[t]
}

// changeSet is the changes of one struct, indexed by the name a file wrote.
type changeSet struct {
	renamed    map[string]Rename
	deprecated map[string]Deprecation
	retired    map[string]Retirement
	values     map[string][]ValueRename // by option
}

// indexChanges checks c against the names t reads and indexes it. It panics on a collision.
//   - live reports a name the struct reads now, and changes whether an entry can act on one. A prefix of options is live and takes no entry.
//   - isName reports whether a name has the shape its kind takes.
//   - A header struct has no value changes.
func indexChanges(t reflect.Type, c Changes, live, changes, isName func(string) bool, header bool) *changeSet {
	s := &changeSet{renamed: map[string]Rename{}, deprecated: map[string]Deprecation{}, retired: map[string]Retirement{}, values: map[string][]ValueRename{}}
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("notation: %s: %s", t.Name(), fmt.Sprintf(format, args...)))
	}
	used := map[string]string{}
	old := func(name, what string) {
		switch {
		case !isName(name):
			fail("%q is not a name this struct reads", name)
		case live(name):
			fail("the old name %q of a %s is a live name", name, what)
		case used[name] != "":
			fail("%q is both a %s and a %s", name, used[name], what)
		}
		used[name] = what
	}
	for _, r := range c.Renamed {
		old(r.Old, "rename")
		if !changes(r.New) {
			fail("%q is renamed to %q, which is not read", r.Old, r.New)
		}
		s.renamed[r.Old] = r
	}
	for _, r := range c.Retired {
		old(r.Name, "retirement")
		s.retired[r.Name] = r
	}
	for _, d := range c.Deprecated {
		if !changes(d.Name) {
			fail("%q is deprecated but is not read", d.Name)
		}
		if _, dup := s.deprecated[d.Name]; dup {
			fail("%q is deprecated twice", d.Name)
		}
		s.deprecated[d.Name] = d
	}
	if header && len(c.Values) > 0 {
		fail("a header struct has no values to change")
	}
	for _, v := range c.Values {
		if !changes(v.Option) {
			fail("a value of %q changes, but it is not read", v.Option)
		}
		for _, other := range s.values[v.Option] {
			if other.Old == v.Old {
				fail("the value %q of %q changes twice", v.Old, v.Option)
			}
		}
		s.values[v.Option] = append(s.values[v.Option], v)
	}
	return s
}

// value reads text, written for option, as the current spelling of each old value of option. A list is read value by value.
// changed lists the old values met.
func (s *changeSet) value(t reflect.Type, option, text string) (out string, changed []ValueRename) {
	list := s.values[option]
	if len(list) == 0 {
		return text, nil
	}
	swap := func(v string) string {
		for _, c := range list {
			if c.Old == v {
				changed = append(changed, c)
				return c.New
			}
		}
		return v
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Slice || reflect.PointerTo(t).Implements(textUnmarshaler) {
		return swap(text), changed
	}
	entries := strings.Split(text, ",")
	for i, e := range entries {
		entries[i] = swap(e)
	}
	return strings.Join(entries, ","), changed
}

// ErrRetired is a name that was retired. The problem is the retirement's message.
var ErrRetired = errors.New("retired name")

// SplitRetired takes the retired-name problems out of err, which is a problem or several joined. A reader that skips a retired header warns of them and keeps rest.
func SplitRetired(err error) (retired []*Error, rest error) {
	var kept []error
	var walk func(error)
	walk = func(e error) {
		switch v := e.(type) {
		case nil:
		case interface{ Unwrap() []error }:
			for _, each := range v.Unwrap() {
				walk(each)
			}
		case *Error:
			if errors.Is(v, ErrRetired) {
				retired = append(retired, v)
			} else {
				kept = append(kept, v)
			}
		default:
			kept = append(kept, e)
		}
	}
	walk(err)
	return retired, errors.Join(kept...)
}

var warnedProblems sync.Map

// WarnProblems prints the warnings of path as one headline and one line each, each line once in a run.
func WarnProblems(path string, problems []*Error) {
	var lines []string
	for _, p := range problems {
		c := *p
		c.File = path
		line := c.Error()
		if _, seen := warnedProblems.LoadOrStore(line, true); !seen {
			lines = append(lines, line)
		}
	}
	if len(lines) > 0 {
		utils.PrintWarning("Warnings in %s:\n%s", path, strings.Join(lines, "\n"))
	}
}

func warning(a Annotation, option, format string, args ...any) *Error {
	return &Error{Key: a.Key, Line: a.Line, Option: option, Err: fmt.Errorf(format, args...)}
}
