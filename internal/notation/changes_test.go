package notation

import (
	"errors"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/lifecycle"
)

var (
	since13 = lifecycle.Record{DeprecatedIn: "1.3.0"}
	until20 = lifecycle.Record{DeprecatedIn: "1.3.0", RetiredIn: "2.0.0"}
)

type changedDep struct {
	Name    string   `part:",value"`
	Minimum string   `part:"minimum"`
	Loose   string   `part:"loose"`
	Sort    string   `part:"sort"`
	Order   []string `part:"order"`
	Line    int      `part:",line"`
}

var _ = Declare[changedDep](Changes{
	{Name: "min", New: "minimum", Record: until20},
	{Name: "loose", Message: "write nothing", Record: since13},
	{Name: "strict", Message: "delete it", Record: until20},
	{Name: "sort", Value: "desc", New: "down", Record: since13},
	{Name: "sort", Value: "random", Message: "write sort=down", Record: until20},
	{Name: "order", Value: "desc", New: "down", Record: since13},
})

type changedFile struct {
	Deps []changedDep `key:"#DEP"`
	Desc string       `key:"#DESCRIPTION"`
	Test string       `key:"#TEST"`
	Type string       `key:"#TYPE"`
}

var _ = Declare[changedFile](Changes{
	{Name: "#DESC", New: "#DESCRIPTION", Record: until20},
	{Name: "#TEST", Message: "use a script", Record: since13},
	{Name: "#STRICT", Message: "delete it", Record: until20},
	{Name: "#TYPE", Value: "data", New: "dataset", Record: until20},
})

// clientIs sets the client's release for one test.
func clientIs(t *testing.T, version string) {
	t.Helper()
	old := lifecycle.Client
	lifecycle.Client = version
	t.Cleanup(func() { lifecycle.Client = old })
}

func decodeChanged(t *testing.T, text string) (changedDep, []*Error, error) {
	t.Helper()
	anns := Scan([]byte("#DEP: " + text + "\n"))
	var d changedDep
	warns, err := Decode(anns[0], &d)
	return d, warns, err
}

func warningTexts(warns []*Error) []string {
	out := make([]string, len(warns))
	for i, w := range warns {
		out[i] = w.Message()
	}
	return out
}

// An old name decodes into the new field and warns, with the line and the option as written.
func TestDecodeReadsAnOldNameAsTheNewOne(t *testing.T) {
	d, warns, err := decodeChanged(t, "a/1 min=1.2")
	if err != nil || d.Minimum != "1.2" {
		t.Fatalf("d = %+v, err = %v", d, err)
	}
	if len(warns) != 1 || warns[0].Message() != "#DEP: min= is deprecated since 1.3.0; use minimum=" || warns[0].Option != "min" || warns[0].Line != 1 {
		t.Errorf("warnings = %v", warningTexts(warns))
	}
}

func TestDecodeRefusesTheOldAndTheNewNameOnOneLine(t *testing.T) {
	_, _, err := decodeChanged(t, "a/1 min=1 minimum=2")
	if !errors.Is(err, ErrOption) || !strings.Contains(err.Error(), "min= and minimum= are the same option") {
		t.Errorf("err = %v", err)
	}
	if _, _, err := decodeChanged(t, "a/1 minimum=1 minimum=2"); !errors.Is(err, ErrOption) || !strings.Contains(err.Error(), "minimum= is written twice") {
		t.Errorf("err = %v", err)
	}
}

func TestDecodeReadsADeprecatedNameAndWarns(t *testing.T) {
	d, warns, err := decodeChanged(t, "a/1 loose=x")
	if err != nil || d.Loose != "x" {
		t.Fatalf("d = %+v, err = %v", d, err)
	}
	if got := warningTexts(warns); len(got) != 1 || got[0] != "#DEP: loose= is deprecated since 1.3.0: write nothing" {
		t.Errorf("warnings = %v", got)
	}
}

// Below RetiredIn a deprecated spelling warns. From that release on it is refused, whatever label or suffix the client has.
func TestDecodeRefusesARetiredSpellingFromItsRelease(t *testing.T) {
	for line, want := range map[string]string{
		"a/1 min=1":       "min= was renamed to minimum= in 1.3.0 and retired in 2.0.0",
		"a/1 sort=random": "sort=random was retired in 2.0.0: write sort=down",
	} {
		for _, version := range []string{"", "1.9.0"} {
			clientIs(t, version)
			if _, warns, err := decodeChanged(t, line); err != nil || len(warns) != 1 {
				t.Errorf("%q at %q: warnings = %v, err = %v", line, version, warningTexts(warns), err)
			}
		}
		for _, version := range []string{"2.0.0", "2.0.0-rc1", "2.1.0+abc"} {
			clientIs(t, version)
			_, _, err := decodeChanged(t, line)
			var at *Error
			if !errors.Is(err, ErrRetired) || !errors.As(err, &at) || at.Option == "" || at.Err.Error() != want {
				t.Errorf("%q at %s: err = %v", line, version, err)
			}
		}
	}
}

// An old value reads as the new one, in a list value by value, and warns for each.
func TestDecodeReadsAnOldValueAsTheNewOne(t *testing.T) {
	d, warns, err := decodeChanged(t, "a/1 sort=desc order=up,desc,desc")
	if err != nil || d.Sort != "down" || strings.Join(d.Order, ",") != "up,down,down" {
		t.Fatalf("d = %+v, err = %v", d, err)
	}
	if got := warningTexts(warns); len(got) != 3 || got[0] != "#DEP: sort=desc is deprecated since 1.3.0; use sort=down" {
		t.Errorf("warnings = %v", got)
	}
	if d, warns, _ := decodeChanged(t, "a/1 sort=down"); d.Sort != "down" || len(warns) != 0 {
		t.Errorf("the new value warned: %v", warns)
	}
}

func TestDecodeHeaderReadsAnOldKeyAsTheNewOne(t *testing.T) {
	var f changedFile
	warns, err := DecodeHeader([]byte("#DESC: a tool\n#TEST: run\n"), &f)
	if err != nil || f.Desc != "a tool" || f.Test != "run" {
		t.Fatalf("f = %+v, err = %v", f, err)
	}
	got := warningTexts(warns)
	if len(got) != 2 || got[0] != "#DESC: #DESC is deprecated since 1.3.0; use #DESCRIPTION" || got[1] != "#TEST: #TEST is deprecated since 1.3.0: use a script" {
		t.Errorf("warnings = %v", got)
	}
	// One line is all the key takes, whichever name wrote it.
	if _, err := DecodeHeader([]byte("#DESC: a\n#DESCRIPTION: b\n"), &f); !errors.Is(err, ErrHeader) {
		t.Errorf("err = %v", err)
	}
}

// A text header's value follows its entry as an option's value does, whatever its case, and a retired one is not a header to skip.
func TestDecodeHeaderAppliesTheEntryOfAHeaderValue(t *testing.T) {
	var f changedFile
	warns, err := DecodeHeader([]byte("#TYPE: DATA\n"), &f)
	if got := warningTexts(warns); err != nil || f.Type != "dataset" || len(got) != 1 || got[0] != "#TYPE: data is deprecated since 1.3.0; use dataset" {
		t.Errorf("type = %q, warnings = %v, err = %v", f.Type, got, err)
	}
	f = changedFile{}
	if warns, err := DecodeHeader([]byte("#TYPE: app\n"), &f); err != nil || f.Type != "app" || len(warns) != 0 {
		t.Errorf("type = %q, warnings = %v, err = %v", f.Type, warningTexts(warns), err)
	}
	clientIs(t, "2.0.0")
	_, err = DecodeHeader([]byte("#TYPE: data\n"), &f)
	retired, rest := SplitRetired(err)
	if retired != nil || !errors.Is(rest, ErrRetired) || !strings.Contains(rest.Error(), "#TYPE: data was renamed to dataset in 1.3.0 and retired in 2.0.0") {
		t.Errorf("retired = %v, rest = %v", retired, rest)
	}
}

func TestDecodeHeaderRefusesARetiredKeyAndSplitRetiredTakesItOut(t *testing.T) {
	clientIs(t, "2.0.0")
	var f changedFile
	_, err := DecodeHeader([]byte("#STRICT: yes\n#DEP: a/1 min=1\n"), &f)
	if !errors.Is(err, ErrRetired) {
		t.Fatalf("err = %v", err)
	}
	retired, rest := SplitRetired(err)
	if len(retired) != 1 || retired[0].Key != "#STRICT" || retired[0].Err.Error() != "#STRICT was retired in 2.0.0: delete it" {
		t.Errorf("retired = %v", retired)
	}
	// A retired option is not a header to skip, so its line stays refused.
	if !errors.Is(rest, ErrRetired) || !strings.Contains(rest.Error(), "min= was renamed") {
		t.Errorf("rest = %v", rest)
	}
	if retired, rest := SplitRetired(nil); retired != nil || rest != nil {
		t.Errorf("nothing to split: %v %v", retired, rest)
	}
}

// A table that breaks a rule panics, either where it is declared or when its struct is first decoded.
func TestDeclarePanicsOnAMistake(t *testing.T) {
	type declares struct {
		Name string `part:",value"`
		Min  string `part:"minimum"`
		Sort string `part:"sort"`
	}
	type decoded struct {
		Name string `part:",value"`
	}
	type dup struct {
		Name string `part:",value"`
	}
	Declare[dup](Changes{})
	if _, err := Decode(Annotation{Key: "#X", Value: "a", Line: 1}, &decoded{}); err != nil {
		t.Fatal(err)
	}
	entry := func(c Change) func() { return func() { Declare[declares](Changes{c}) } }
	for name, fn := range map[string]func(){
		"no name":                   entry(Change{Message: "m", Record: since13}),
		"no release":                entry(Change{Name: "sort"}),
		"rename w/o DeprecatedIn":   entry(Change{Name: "min", New: "minimum"}),
		"retired w/o DeprecatedIn":  entry(Change{Name: "x", Message: "m", Record: lifecycle.Record{RetiredIn: "2.0.0"}}),
		"deprecated says nothing":   entry(Change{Name: "sort", Record: since13}),
		"a new name and a message":  entry(Change{Name: "min", New: "minimum", Message: "m", Record: since13}),
		"retired before the warn":   entry(Change{Name: "sort", Message: "m", Record: lifecycle.Record{DeprecatedIn: "2.0.0", RetiredIn: "1.0.0"}}),
		"not a version":             entry(Change{Name: "sort", Message: "m", Record: lifecycle.Record{DeprecatedIn: "soon"}}),
		"value changes to itself":   entry(Change{Name: "sort", Value: "a", New: "a", Record: since13}),
		"declared twice":            func() { Declare[dup](nil) },
		"declared after a decode":   func() { Declare[decoded](nil) },
		"declared for a non-struct": func() { Declare[int](nil) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			fn()
		}()
	}
}

func TestFirstDecodePanicsOnAnEntryThatDoesNotFit(t *testing.T) {
	type live struct {
		Name string `part:",value"`
		Min  string `part:"min"`
		New  string `part:"new"`
	}
	type twice struct {
		Name string `part:",value"`
		New  string `part:"new"`
	}
	type missing struct {
		Name string `part:",value"`
	}
	type valueless struct {
		Name string `part:",value"`
	}
	type unread struct {
		Name string `part:",value"`
	}
	type unadded struct {
		Name string `part:",value"`
	}
	type prefixed struct {
		Name string            `part:",value"`
		Slot map[string]string `part:"slot.*"`
	}
	type prefixValue struct {
		Name string            `part:",value"`
		Slot map[string]string `part:"slot.*"`
	}
	type headerValue struct {
		Deps []changedDep `key:"#DEP"`
	}
	added := lifecycle.Record{AddedIn: "1.1.0"}
	Declare[live](Changes{{Name: "min", New: "new", Record: since13}})
	Declare[twice](Changes{{Name: "old", New: "new", Record: since13}, {Name: "old", Message: "m", Record: since13}})
	Declare[missing](Changes{{Name: "old", New: "gone", Record: since13}})
	Declare[valueless](Changes{{Name: "nothing", Value: "a", New: "b", Record: since13}})
	Declare[unread](Changes{{Name: "gone", Message: "m", Record: since13}})
	Declare[unadded](Changes{{Name: "gone", Record: added}})
	Declare[prefixed](Changes{{Name: "slot", Message: "m", Record: since13}})
	Declare[prefixValue](Changes{{Name: "slot", Value: "a", New: "b", Record: since13}})
	Declare[headerValue](Changes{{Name: "#DEP", Value: "a", New: "b", Record: since13}})
	decode := func(dst any) func() {
		return func() { Decode(Annotation{Key: "#X", Value: "a", Line: 1}, dst) }
	}
	for name, fn := range map[string]func(){
		"an old name that is live":  decode(&live{}),
		"a name with two entries":   decode(&twice{}),
		"a rename to nothing":       decode(&missing{}),
		"a value of no option":      decode(&valueless{}),
		"a deprecation of nothing":  decode(&unread{}),
		"an addition of nothing":    decode(&unadded{}),
		"a deprecated prefix":       decode(&prefixed{}),
		"a value of a prefix":       decode(&prefixValue{}),
		"a value of no text header": func() { DecodeHeader(nil, &headerValue{}) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			fn()
		}()
	}
}
