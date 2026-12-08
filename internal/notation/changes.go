package notation

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"

	"github.com/condatainer/condatainer/internal/lifecycle"
	"github.com/condatainer/condatainer/internal/utils"
)

// Change is the life of one name of a struct, or of one value of an option or of a text header.
//   - A header struct names its headers, as "#DEP". A declaration struct names its options, as "min".
//   - AddedIn alone records an addition. DeprecatedIn needs New or Message, and RetiredIn needs DeprecatedIn.
type Change struct {
	Name    string
	Value   string // a value of Name, when the entry is about one value. A header's value is matched without case.
	New     string // the spelling that replaces Name, or Value when that is set
	Message string // what to write instead, when there is no New
	lifecycle.Record
}

// Changes is the table of one struct: one entry for each name or value that has a history.
type Changes []Change

// retired reports whether the client has reached the release that retires the entry.
func (c Change) retired() bool { return c.Retired(lifecycle.Release()) }

// spellings is how a message writes the entry and what replaces it, such as "#DESC", "min=" or "sort=desc".
// A header's value stands alone, since its message follows the header's name.
func (c Change) spellings() (old, replacement string) {
	header := strings.HasPrefix(c.Name, "#")
	switch {
	case c.Value != "" && header:
		return c.Value, c.New
	case c.Value != "":
		return c.Name + "=" + c.Value, c.Name + "=" + c.New
	case header:
		return c.Name, c.New
	}
	return c.Name + "=", c.New + "="
}

// subject is how a message about the entry starts, before its verb.
// A header's own message follows its name, so it starts with none.
func (c Change) subject() string {
	if c.Value == "" && strings.HasPrefix(c.Name, "#") {
		return ""
	}
	old, _ := c.spellings()
	return old + " "
}

// warning is what a line that writes a deprecated spelling is told.
func (c Change) warning() string {
	_, replacement := c.spellings()
	if c.New != "" {
		return fmt.Sprintf("%sis deprecated since %s; use %s", c.subject(), c.DeprecatedIn, replacement)
	}
	return fmt.Sprintf("%sis deprecated since %s: %s", c.subject(), c.DeprecatedIn, c.Message)
}

// refusal is the problem of a line that writes a retired spelling.
func (c Change) refusal() error {
	_, replacement := c.spellings()
	if c.New != "" {
		return utils.Refuse(ErrRetired, "%swas renamed to %s in %s and retired in %s", c.subject(), replacement, c.DeprecatedIn, c.RetiredIn)
	}
	return utils.Refuse(ErrRetired, "%swas retired in %s: %s", c.subject(), c.RetiredIn, c.Message)
}

var (
	changesMu sync.Mutex
	declared  = map[reflect.Type]Changes{}
)

// Declare registers the changes of struct T, and returns them. A struct is declared once, and before it is first decoded.
//   - Each entry's releases must pass the record check, and be the ones its fields call for.
//   - Declare panics on a mistake of the code. A name that does not fit the struct is found when T is first decoded.
func Declare[T any](c Changes) Changes {
	t := reflect.TypeFor[T]()
	if t.Kind() != reflect.Struct {
		panic(fmt.Sprintf("notation: Declare needs a struct, not %s", t))
	}
	for _, e := range c {
		fail := func(format string, args ...any) {
			panic(fmt.Sprintf("notation: %s: the entry %q %s", t.Name(), e.Name, fmt.Sprintf(format, args...)))
		}
		if err := e.Check(); err != nil {
			fail("has %v", err)
		}
		switch {
		case e.Name == "":
			fail("has no name")
		case e.DeprecatedIn == "" && (e.RetiredIn != "" || e.New != "" || e.Message != ""):
			fail("has no DeprecatedIn")
		case e.DeprecatedIn == "" && e.AddedIn == "":
			fail("records no release")
		case e.DeprecatedIn != "" && (e.New == "") == (e.Message == ""):
			fail("is deprecated, so it needs New or Message, and not both")
		case e.Value != "" && e.Value == e.New:
			fail("changes the value %q to itself", e.Value)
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

func changesOf(t reflect.Type) Changes {
	changesMu.Lock()
	defer changesMu.Unlock()
	return declared[t]
}

// spelling is a name, or a value of an option.
type spelling struct{ name, value string }

// changeSet is the changes of one struct, indexed by what a file writes.
type changeSet struct {
	entries map[spelling]Change
	since   map[spelling]string // the release that added a spelling
	renames map[string]bool     // the names that replace another
	fold    bool                // values are of text headers, matched without case
}

// at is the spelling of a name, or of one of its values.
func (s *changeSet) at(name, value string) spelling {
	if s.fold {
		value = strings.ToLower(strings.TrimSpace(value))
	}
	return spelling{name, value}
}

// skippable reports whether a client older than the header key only lacks what it adds: it was added, and replaces no name that client reads.
func (s *changeSet) skippable(key string) bool {
	return s.since[spelling{name: key}] != "" && !s.renames[key]
}

// name is the entry of a header or an option.
func (s *changeSet) name(name string) (Change, bool) {
	c, ok := s.entries[spelling{name: name}]
	return c, ok
}

// indexChanges checks c against the names t reads and indexes it. It panics on an entry that does not fit.
//   - live reports a name the struct reads now, and changes whether it can be deprecated or renamed to. A prefix of options is live and takes only an addition.
//   - isName reports whether a name has the shape its kind takes.
//   - text is set for a header struct, and reports a key read as text. Only such a header has values.
//   - An entry with RetiredIn may name what the struct has stopped reading.
func indexChanges(t reflect.Type, c Changes, live, changes, isName, text func(string) bool) *changeSet {
	s := &changeSet{entries: map[spelling]Change{}, since: map[spelling]string{}, renames: map[string]bool{}, fold: text != nil}
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("notation: %s: %s", t.Name(), fmt.Sprintf(format, args...)))
	}
	added := func(at spelling, release string) {
		if release != "" && (s.since[at] == "" || utils.CompareVersions(release, s.since[at]) > 0) {
			s.since[at] = release
		}
	}
	for _, e := range c {
		at := s.at(e.Name, e.Value)
		if _, dup := s.entries[at]; dup {
			fail("%q has two entries", strings.TrimSuffix(e.Name+"="+e.Value, "="))
		}
		switch {
		case !isName(e.Name):
			fail("%q is not a name this struct reads", e.Name)
		case e.Value != "" && text != nil:
			if !text(e.Name) {
				fail("a value of %q has an entry, but it is not a text header", e.Name)
			}
		case e.Value != "":
			if !changes(e.Name) {
				fail("a value of %q has an entry, but the option is not read", e.Name)
			}
		case e.New != "":
			if live(e.Name) {
				fail("the old name %q of a rename is a live name", e.Name)
			}
			if e.RetiredIn == "" && !changes(e.New) {
				fail("%q is renamed to %q, which is not read", e.Name, e.New)
			}
		case e.DeprecatedIn != "":
			if live(e.Name) && !changes(e.Name) {
				fail("%q is a prefix, which takes only an addition", e.Name)
			}
			if e.RetiredIn == "" && !changes(e.Name) {
				fail("%q is deprecated but is not read", e.Name)
			}
		case !live(e.Name):
			fail("%q is added but is not read", e.Name)
		}
		s.entries[at] = e
		added(at, e.AddedIn)
		switch {
		case e.New == "":
		case e.Value != "":
			added(s.at(e.Name, e.New), e.DeprecatedIn)
		default:
			added(spelling{name: e.New}, e.DeprecatedIn)
			s.renames[e.New] = true
		}
	}
	return s
}

// value reads the values written for option, putting each renamed one under its new name.
//   - used lists the entry of each deprecated value met.
//   - A retired value is refused.
func (s *changeSet) value(option string, values []string) (used []Change, err error) {
	for i, v := range values {
		c, ok := s.entries[spelling{option, v}]
		switch {
		case !ok || c.DeprecatedIn == "":
			continue
		case c.retired():
			return used, c.refusal()
		}
		used = append(used, c)
		if c.New != "" {
			values[i] = c.New
		}
	}
	return used, nil
}

// headerValue is the entry of text, the value of the text header key.
func (s *changeSet) headerValue(key, text string) (Change, bool) {
	at := s.at(key, text)
	if at.value == "" {
		return Change{}, false
	}
	c, ok := s.entries[at]
	return c, ok
}

var (
	// ErrRetired is a spelling that was retired. The problem says what became of it.
	ErrRetired = errors.New("retired name")
	// ErrDeprecated is the warning of a spelling that is deprecated.
	ErrDeprecated = errors.New("deprecated name")
)

// retiredHeader marks the refusal of a whole header, which a reader may skip.
type retiredHeader struct{ error }

func (r retiredHeader) Unwrap() error { return r.error }

// SplitRetired takes the retired-header problems out of err, which is a problem or several joined. A reader that skips a retired header warns of them and keeps rest.
//   - A retired option or value stays in rest, since its line is one the reader does read.
//   - A header is told by how DecodeHeader refused it.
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
			var whole retiredHeader
			if errors.As(v.Err, &whole) {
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

// deprecated is the warning for the line a that writes the spelling of c.
func deprecated(a Annotation, option string, c Change) *Error {
	return &Error{Key: a.Key, Line: a.Line, Option: option, Err: utils.Refuse(ErrDeprecated, "%s", c.warning())}
}
