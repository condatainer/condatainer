package notation

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

var errBadVersion = errors.New("bad version")

type testVersion string

func (v *testVersion) UnmarshalText(b []byte) error {
	if string(b) == "bad" {
		return errBadVersion
	}
	*v = testVersion(b)
	return nil
}

type testDep struct {
	Name     string       `part:",value"`
	Min      *testVersion `part:"min"`
	Optional bool         `part:"optional"`
}

type testParam struct {
	Name    string   `part:",value"`
	Default *string  `part:"default"`
	Values  List     `part:"values"`
	Desc    string   `part:"desc"`
	Count   int      `part:"count"`
	Tags    []string `part:"tags"`
}

type testMem struct {
	Value string                 `part:",value"`
	Slots map[string]testVersion `part:"slot.*"`
}

type testText struct {
	Cmd string `part:",text"`
}

type testBare struct {
	Name testVersion `part:",value"`
}

func ptr[T any](v T) *T { return &v }

func TestDecode(t *testing.T) {
	tests := []struct {
		name   string
		line   string
		dst    any // a pointer to a zero struct
		want   any // the struct Decode fills, when it succeeds
		err    error
		option string // the option an Error names
		msg    string // a part of the message
	}{
		{name: "a value", line: "#DEP: star/2.7.11b", dst: &testDep{}, want: &testDep{Name: "star/2.7.11b"}},
		{name: "a value and options", line: "#DEP: star/2.7.11b min=2.7.0 optional=true", dst: &testDep{},
			want: &testDep{Name: "star/2.7.11b", Min: ptr(testVersion("2.7.0")), Optional: true}},
		{name: "an empty value", line: "#DEP:", dst: &testDep{}, want: &testDep{}},
		{name: "words before the first option stay in the value", line: "#DEP: star foo min=1", dst: &testDep{},
			want: &testDep{Name: "star foo", Min: ptr(testVersion("1"))}},
		{name: "a quoted option", line: "#PARAM: auth default=github values=github,microsoft desc='Authentication provider'",
			dst: &testParam{}, want: &testParam{Name: "auth", Default: ptr("github"),
				Values: List{Entries: []string{"github", "microsoft"}}, Desc: "Authentication provider"}},
		{name: "a doubled quote", line: "#PARAM: x desc='it''s'", dst: &testParam{}, want: &testParam{Name: "x", Desc: "it's"}},
		{name: "## and = inside quotes", line: "#PARAM: x desc='a ## b=c'", dst: &testParam{}, want: &testParam{Name: "x", Desc: "a ## b=c"}},
		{name: "an open list", line: "#PARAM: x values=151,101,*", dst: &testParam{},
			want: &testParam{Name: "x", Values: List{Entries: []string{"151", "101"}, Open: true}}},
		{name: "an int and a string list", line: "#PARAM: x count=3 tags=a,b", dst: &testParam{},
			want: &testParam{Name: "x", Count: 3, Tags: []string{"a", "b"}}},
		{name: "a prefix map", line: "#MEM: 48G slot.genome=grch38 slot.index=star", dst: &testMem{},
			want: &testMem{Value: "48G", Slots: map[string]testVersion{"genome": "grch38", "index": "star"}}},
		{name: "a text header is kept as written", line: "#TEST: grep -q 'a b' x=y ## note", dst: &testText{},
			want: &testText{Cmd: "grep -q 'a b' x=y"}},
		{name: "a quoted first word", line: "#ENV: MSG='hello world'", dst: &testParam{}, want: &testParam{Name: "MSG=hello world"}},

		{name: "an unknown option", line: "#DEP: star bogus=1", dst: &testDep{}, err: ErrOption, option: "bogus",
			msg: "valid options are min=, optional="},
		{name: "an unknown prefix", line: "#MEM: 4G other.x=1", dst: &testMem{}, err: ErrOption, option: "other.x", msg: "slot.NAME="},
		{name: "options on a header that takes none", line: "#X: a b=1", dst: &testBare{}, err: ErrOption, option: "b", msg: "takes no options"},
		{name: "an option written twice", line: "#DEP: star min=1 min=2", dst: &testDep{}, err: ErrOption, option: "min"},
		{name: "an option with no value", line: "#DEP: star min=", dst: &testDep{}, err: ErrOption, option: "min"},
		{name: "a word after an option", line: "#DEP: star min=1 extra", dst: &testDep{}, err: ErrSyntax},
		{name: "a quote that never closes", line: "#PARAM: x desc='abc", dst: &testParam{}, err: ErrSyntax},
		{name: "text after a closing quote", line: "#PARAM: x desc='a'b", dst: &testParam{}, err: ErrSyntax},
		{name: "a bad boolean", line: "#DEP: star optional=yes", dst: &testDep{}, err: ErrValue, option: "optional"},
		{name: "a bad int", line: "#PARAM: x count=many", dst: &testParam{}, err: ErrValue, option: "count"},
		{name: "an empty entry", line: "#PARAM: x tags=a,,b", dst: &testParam{}, err: ErrValue, option: "tags"},
		{name: "a bad list", line: "#PARAM: x values=a,*,b", dst: &testParam{}, err: ErrValue, option: "values"},
		{name: "a value type's error", line: "#DEP: star min=bad", dst: &testDep{}, err: errBadVersion, option: "min"},
		{name: "a prefix element's error", line: "#MEM: 4G slot.genome=bad", dst: &testMem{}, err: errBadVersion, option: "slot.genome"},
		{name: "a value field's error", line: "#X: bad", dst: &testBare{}, err: errBadVersion},
		{name: "a broken continuation", line: "#DEP: star \\\necho", dst: &testDep{}, err: ErrContinuation},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			anns := Scan([]byte(tt.line + "\n"))
			if len(anns) != 1 {
				t.Fatalf("Scan(%q) = %#v, want one annotation", tt.line, anns)
			}
			_, err := Decode(anns[0], tt.dst)
			if tt.err == nil {
				if err != nil {
					t.Fatalf("Decode = %v", err)
				}
				if !reflect.DeepEqual(tt.dst, tt.want) {
					t.Errorf("Decode = %#v, want %#v", tt.dst, tt.want)
				}
				return
			}
			if !errors.Is(err, tt.err) {
				t.Fatalf("Decode error = %v, want %v", err, tt.err)
			}
			var e *Error
			if !errors.As(err, &e) || e.Line != 1 || e.Key != anns[0].Key || e.Option != tt.option {
				t.Errorf("Decode error = %#v, want an *Error on line 1 naming option %q", err, tt.option)
			}
			if !strings.Contains(err.Error(), tt.msg) {
				t.Errorf("Decode error = %q, want it to contain %q", err, tt.msg)
			}
		})
	}
}

func TestText(t *testing.T) {
	if v, err := Text(Scan([]byte("#DESC: a long \\\n#  description\n"))[0]); err != nil || v != "a long description" {
		t.Errorf("Text = %q, %v", v, err)
	}
	_, err := Text(Scan([]byte("#DESC: a \\\necho\n"))[0])
	var e *Error
	if !errors.Is(err, ErrContinuation) || !errors.As(err, &e) || e.Line != 1 {
		t.Errorf("Text error = %#v, want ErrContinuation on line 1", err)
	}
}

func TestErrorf(t *testing.T) {
	err := Errorf(Annotation{Key: "#PH", Line: 7}, "default %q is not in values", "x")
	var e *Error
	if !errors.As(err, &e) || e.Line != 7 || err.Error() != `line 7: #PH: default "x" is not in values` {
		t.Errorf("Errorf = %#v", err)
	}
}

// A struct the tags cannot describe is a mistake in the code, so the first decode panics.
func TestDecodePanicsOnABadStruct(t *testing.T) {
	type valueAndText struct {
		A string `part:",value"`
		B string `part:",text"`
	}
	type textAndOption struct {
		A string `part:",text"`
		B string `part:"b"`
	}
	type noValue struct {
		B string `part:"b"`
	}
	type twice struct {
		A string `part:",value"`
		B string `part:"b"`
		C string `part:"b"`
	}
	type badType struct {
		A string  `part:",value"`
		B float64 `part:"b"`
	}
	type badName struct {
		A string `part:",value"`
		B string `part:"2big"`
	}
	type prefixClash struct {
		A string            `part:",value"`
		B string            `part:"slot"`
		C map[string]string `part:"slot.*"`
	}
	type badPrefixField struct {
		A string `part:",value"`
		B string `part:"slot.*"`
	}
	for name, dst := range map[string]any{
		"not a pointer":           testDep{},
		"a value and a text":      &valueAndText{},
		"a text and an option":    &textAndOption{},
		"no value field":          &noValue{},
		"an option tagged twice":  &twice{},
		"an unsupported type":     &badType{},
		"a bad option name":       &badName{},
		"a prefix and an option":  &prefixClash{},
		"a prefix that is no map": &badPrefixField{},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Errorf("Decode did not panic")
				}
			}()
			_, _ = Decode(Annotation{Key: "#X", Value: "a", Line: 1}, dst)
		})
	}
}

func TestList(t *testing.T) {
	var l List
	if err := l.UnmarshalText([]byte("50,22,*")); err != nil || !reflect.DeepEqual(l, List{Entries: []string{"50", "22"}, Open: true}) {
		t.Errorf("List = %#v, %v", l, err)
	}
	for _, bad := range []string{"", "a,,b", "a,", "*,a", "a,*,*", "*"} {
		if err := new(List).UnmarshalText([]byte(bad)); !errors.Is(err, ErrValue) {
			t.Errorf("List %q error = %v, want ErrValue", bad, err)
		}
	}
}

// sort= is up or down and nothing else.
func TestSort(t *testing.T) {
	for _, ok := range []Sort{SortUp, SortDown} {
		var s Sort
		if err := s.UnmarshalText([]byte(ok)); err != nil || s != ok {
			t.Errorf("Sort(%q) = %q, %v", ok, s, err)
		}
	}
	for _, bad := range []string{"", "desc", "DOWN", "newest"} {
		if err := new(Sort).UnmarshalText([]byte(bad)); !errors.Is(err, ErrValue) {
			t.Errorf("Sort(%q) error = %v, want ErrValue", bad, err)
		}
	}
}

// A list keeps the order sort= declares in version order, so 2.7.9a sorts below 2.7.11b, and no sort= keeps any order. A last * is no value.
func TestSortOutOfOrder(t *testing.T) {
	tests := []struct {
		sort    Sort
		entries []string
		want    int
	}{
		{SortDown, []string{"2.7.11b", "2.7.9a", "2.7.4"}, -1},
		{SortDown, []string{"2.7.9a", "2.7.11b"}, 1},
		{SortUp, []string{"2.7.9a", "2.7.11b"}, -1},
		{SortUp, []string{"1.0", "3.0", "2.0"}, 2},
		{"", []string{"1.0", "3.0", "2.0"}, -1},
		{SortDown, []string{"1.0"}, -1},
		{SortDown, []string{"151", "101", "*"}, -1},
		{SortDown, []string{"101", "151", "*"}, 1},
	}
	for _, tc := range tests {
		if got := tc.sort.OutOfOrder(tc.entries); got != tc.want {
			t.Errorf("Sort(%q).OutOfOrder(%v) = %d, want %d", tc.sort, tc.entries, got, tc.want)
		}
	}
}

// The problems of one file print under one headline, sorted by line, and an embedded file's leave out what is accepted.
func TestInFile(t *testing.T) {
	var f struct {
		Main Flag   `key:"#MAIN"`
		Desc string `key:"#DESC"`
	}
	text := "#DESC: a\n#MAIN: no\n#NOPE: x\n"
	_, decoded := DecodeHeader([]byte(text), &f)
	err := InFile("bad.sh", ErrorAt("#DESC", 3, "late"), decoded, errors.New("of the whole file"))
	want := "Cannot parse bad.sh:\n" +
		"bad.sh: of the whole file\n" +
		`bad.sh:2: #MAIN: "no" is not a flag value; a flag is written bare, or as true or false` + "\n" +
		"bad.sh:3: #DESC: late\n" +
		"bad.sh:3: #NOPE: is not a header read here"
	if err == nil || err.Error() != want || !errors.Is(err, ErrValue) || !errors.Is(err, ErrHeader) {
		t.Errorf("InFile =\n%v\nwant\n%s", err, want)
	}
	embedded, ok := Embedded(fmt.Errorf("read: %w", err), "embedded recipe")
	if !ok || !strings.Contains(embedded.Lines(), `embedded recipe:2: #MAIN: "no" is not a flag value`+"\n") || strings.Contains(embedded.Lines(), "is written bare") {
		t.Errorf("Embedded = %v", embedded)
	}
	if InFile("bad.sh", nil) != nil {
		t.Error("a file with no problem has an error")
	}
}
