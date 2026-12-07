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
	Renamed:    []Rename{{Old: "min", New: "minimum", Record: until20}},
	Deprecated: []Deprecation{{Name: "loose", Message: "write nothing", Record: since13}},
	Retired:    []Retirement{{Name: "strict", Message: "strict= was retired in 2.0.0; delete it", Record: lifecycle.Record{RetiredIn: "2.0.0"}}},
	Values: []ValueRename{
		{Option: "sort", Old: "desc", New: "down", Record: since13},
		{Option: "order", Old: "desc", New: "down", Record: since13},
	},
})

type changedFile struct {
	Deps []changedDep `key:"#DEP"`
	Desc string       `key:"#DESCRIPTION"`
	Test string       `key:"#TEST"`
}

var _ = Declare[changedFile](Changes{
	Renamed:    []Rename{{Old: "#DESC", New: "#DESCRIPTION", Record: until20}},
	Deprecated: []Deprecation{{Name: "#TEST", Message: "use a script", Record: since13}},
	Retired:    []Retirement{{Name: "#STRICT", Message: "#STRICT was retired in 2.0.0", Record: lifecycle.Record{RetiredIn: "2.0.0"}}},
})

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

func TestDecodeRefusesARetiredNameWithItsMessage(t *testing.T) {
	_, _, err := decodeChanged(t, "a/1 strict=true")
	var at *Error
	if !errors.Is(err, ErrRetired) || !errors.As(err, &at) || at.Option != "strict" || at.Err.Error() != "strict= was retired in 2.0.0; delete it" {
		t.Errorf("err = %v", err)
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

func TestDecodeHeaderRefusesARetiredKeyAndSplitRetiredTakesItOut(t *testing.T) {
	var f changedFile
	_, err := DecodeHeader([]byte("#STRICT: yes\n#DEP: a/1 bogus=1\n"), &f)
	if !errors.Is(err, ErrRetired) || !errors.Is(err, ErrOption) {
		t.Fatalf("err = %v", err)
	}
	retired, rest := SplitRetired(err)
	if len(retired) != 1 || retired[0].Key != "#STRICT" || retired[0].Err.Error() != "#STRICT was retired in 2.0.0" {
		t.Errorf("retired = %v", retired)
	}
	if errors.Is(rest, ErrRetired) || !errors.Is(rest, ErrOption) {
		t.Errorf("rest = %v", rest)
	}
	if retired, rest := SplitRetired(nil); retired != nil || rest != nil {
		t.Errorf("nothing to split: %v %v", retired, rest)
	}
}

func TestAllChangesListsEachDeclaredStruct(t *testing.T) {
	var names []string
	for _, tb := range AllChanges() {
		names = append(names, tb.Type.Name())
	}
	got := strings.Join(names, ",")
	if !strings.Contains(got, "changedDep") || !strings.Contains(got, "changedFile") {
		t.Errorf("tables = %s", got)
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
	for name, fn := range map[string]func(){
		"rename w/o DeprecatedIn": func() { Declare[declares](Changes{Renamed: []Rename{{Old: "min", New: "minimum"}}}) },
		"retired w/o RetiredIn":   func() { Declare[declares](Changes{Retired: []Retirement{{Name: "x", Message: "m", Record: since13}}}) },
		"retired w/o message": func() {
			Declare[declares](Changes{Retired: []Retirement{{Name: "x", Record: lifecycle.Record{RetiredIn: "2.0.0"}}}})
		},
		"retired before the warn": func() {
			Declare[declares](Changes{Deprecated: []Deprecation{{Name: "sort", Record: lifecycle.Record{DeprecatedIn: "2.0.0", RetiredIn: "1.0.0"}}}})
		},
		"not a version": func() {
			Declare[declares](Changes{Deprecated: []Deprecation{{Name: "sort", Record: lifecycle.Record{DeprecatedIn: "soon"}}}})
		},
		"value changes to itself": func() {
			Declare[declares](Changes{Values: []ValueRename{{Option: "sort", Old: "a", New: "a", Record: since13}}})
		},
		"declared twice":            func() { Declare[dup](Changes{}) },
		"declared after a decode":   func() { Declare[decoded](Changes{}) },
		"declared for a non-struct": func() { Declare[int](Changes{}) },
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

func TestFirstDecodePanicsOnACollision(t *testing.T) {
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
	Declare[live](Changes{Renamed: []Rename{{Old: "min", New: "new", Record: since13}}})
	Declare[twice](Changes{
		Renamed: []Rename{{Old: "old", New: "new", Record: since13}},
		Retired: []Retirement{{Name: "old", Message: "m", Record: lifecycle.Record{RetiredIn: "2.0.0"}}},
	})
	Declare[missing](Changes{Renamed: []Rename{{Old: "old", New: "gone", Record: since13}}})
	Declare[valueless](Changes{Values: []ValueRename{{Option: "nothing", Old: "a", New: "b", Record: since13}}})
	type prefixed struct {
		Name string            `part:",value"`
		Slot map[string]string `part:"slot.*"`
	}
	type prefixValue struct {
		Name string            `part:",value"`
		Slot map[string]string `part:"slot.*"`
	}
	Declare[prefixed](Changes{Deprecated: []Deprecation{{Name: "slot", Message: "m", Record: since13}}})
	Declare[prefixValue](Changes{Values: []ValueRename{{Option: "slot", Old: "a", New: "b", Record: since13}}})
	for name, dst := range map[string]any{
		"an old name that is live":    &live{},
		"an old name used twice":      &twice{},
		"a rename to nothing":         &missing{},
		"a value change of no option": &valueless{},
		"a deprecated prefix":         &prefixed{},
		"a value change of a prefix":  &prefixValue{},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			Decode(Annotation{Key: "#X", Value: "a", Line: 1}, dst)
		}()
	}
}
