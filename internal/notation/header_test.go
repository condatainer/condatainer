package notation

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/lifecycle"
)

type lineDep struct {
	Name string `part:",value"`
	Min  string `part:"min"`
	Line int    `part:",line"`
}

type headerFile struct {
	Desc  string    `key:"#DESC"`
	Deps  []lineDep `key:"#DEP"`
	Tests []string  `key:"#TEST"`
	Main  lineDep   `key:"#MAIN"`
}

// A field reads its key: a string as text, a struct through Decode, and a slice every line in order.
func TestDecodeHeaderReadsEachKeyIntoItsField(t *testing.T) {
	var f headerFile
	text := "#!/bin/bash\n#DESC: a tool ## for people\n#DEP: a/1 min=1\n#TEST: tool | grep -q 'x'\n#DEP: b/2\n#TEST: true\n#MAIN: m\necho\n#DEP: late/1\n"
	if _, err := DecodeHeader([]byte(text), &f); err != nil {
		t.Fatal(err)
	}
	if f.Desc != "a tool" || f.Main.Name != "m" || f.Main.Line != 7 {
		t.Errorf("Desc = %q, Main = %+v", f.Desc, f.Main)
	}
	if len(f.Deps) != 2 || f.Deps[0] != (lineDep{Name: "a/1", Min: "1", Line: 3}) || f.Deps[1].Name != "b/2" || f.Deps[1].Line != 5 {
		t.Errorf("Deps = %+v, want the two in the header block, in order, with their lines", f.Deps)
	}
	if !slices.Equal(f.Tests, []string{"tool | grep -q 'x'", "true"}) {
		t.Errorf("Tests = %q", f.Tests)
	}
	if !slices.Equal(Keys(&f), []string{"#DESC", "#DEP", "#TEST", "#MAIN"}) {
		t.Errorf("Keys = %v", Keys(&f))
	}
}

// A refusal of a header names the kind of file and the client's release, each when it is known.
func TestNotAHeader(t *testing.T) {
	old := lifecycle.Client
	t.Cleanup(func() { lifecycle.Client = old })
	for _, tc := range []struct{ kind, client, want string }{
		{"build recipe", "1.2.0", "is not a build recipe header in CondaTainer 1.2.0"},
		{"helper", "", "is not a helper header"},
		{"", "1.2.0", "is not a header read here in CondaTainer 1.2.0"},
	} {
		lifecycle.Client = tc.client
		if got := NotAHeader(tc.kind); got != tc.want {
			t.Errorf("NotAHeader(%q) with client %q = %q, want %q", tc.kind, tc.client, got, tc.want)
		}
	}
}

// A key with no field is refused unless passed over, a one-line key written twice is refused, and every problem is reported.
func TestDecodeHeaderRefusesWhatItDoesNotRead(t *testing.T) {
	var f headerFile
	text := "#DEPS: a/1\n#DESC: one\n#DESC: two\n#NCPU: 4\n#DEP: a/1 bogus=1\n"
	_, err := DecodeHeader([]byte(text), &f, "#NCPU")
	for _, want := range []string{"line 1: #DEPS: is not a header read here", "line 3: #DESC: it is written on line 2 too", "line 5: #DEP: unknown option bogus="} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to contain %q", err, want)
		}
	}
	if !errors.Is(err, ErrHeader) || !errors.Is(err, ErrOption) || strings.Contains(err.Error(), "NCPU") {
		t.Errorf("err = %v, want ErrHeader and ErrOption, and #NCPU passed over", err)
	}
	if f.Desc != "one" {
		t.Errorf("Desc = %q, want the first line kept", f.Desc)
	}
}

// A field type the decoder cannot fill panics the first time the struct is used.
func TestDecodeHeaderPanicsOnABadStruct(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("an int field did not panic")
		}
	}()
	var bad struct {
		N int `key:"#NCPU"`
	}
	_, _ = DecodeHeader([]byte("#NCPU: 4\n"), &bad)
}

type mountPart struct {
	Deps []lineDep `key:"#DEP"`
	Last lineDep   `key:"#MAIN"`
}

type jobPart struct {
	Tests []string `key:"#TEST"`
	Last  string   `key:"#NAME"`
}

type composedFile struct {
	Desc string `key:"#DESC"`
	mountPart
	jobPart
	Note string `key:"#NOTE"`
}

// A part embedded with no tag reads its keys beside the struct's own, and Keys lists them where the part sits.
func TestDecodeHeaderReadsEachPart(t *testing.T) {
	var f composedFile
	text := "#DEP: a/1\n#NAME: job\n#DESC: d\n#MAIN: m\n#TEST: true\n#NOTE: n\n#DEP: b/2\n"
	if _, err := DecodeHeader([]byte(text), &f); err != nil {
		t.Fatal(err)
	}
	if f.Desc != "d" || f.Note != "n" || len(f.Deps) != 2 || f.Deps[1].Name != "b/2" || f.mountPart.Last.Name != "m" || f.jobPart.Last != "job" || !slices.Equal(f.Tests, []string{"true"}) {
		t.Errorf("read %+v", f)
	}
	if want := []string{"#DESC", "#DEP", "#MAIN", "#TEST", "#NAME", "#NOTE"}; !slices.Equal(Keys(f), want) {
		t.Errorf("Keys = %v, want %v", Keys(f), want)
	}
	_, err := DecodeHeader([]byte("#DEP: a/1 bogus=1\n#NAME: x\n#NAME: y\n"), &composedFile{})
	if !errors.Is(err, ErrOption) || !errors.Is(err, ErrHeader) {
		t.Errorf("err = %v, want a problem from each part", err)
	}
}

type deepPart struct{ mountPart }

type twicePart struct {
	Desc string `key:"#DESC"`
}

// An embedded field that is not an untagged part by value, or a key two fields claim, panics when the struct is planned.
func TestDecodeHeaderPanicsOnABadPart(t *testing.T) {
	cases := []struct {
		dst  any
		want string
	}{
		{&struct{ *mountPart }{}, "embedded by value"},
		{&struct {
			mountPart `key:"#DEP"`
		}{}, "has no key tag"},
		{&struct{ deepPart }{}, "a part embeds no part"},
		{&struct {
			Desc string `key:"#DESC"`
			twicePart
		}{}, "#DESC is tagged twice"},
	}
	for _, c := range cases {
		func() {
			defer func() {
				if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), c.want) {
					t.Errorf("%T: panic %v, want one saying %q", c.dst, r, c.want)
				}
			}()
			_, _ = DecodeHeader([]byte("#DESC: d\n"), c.dst)
		}()
	}
}

type updatePart struct {
	Updates []lineDep `key:"#UPDATE"`
}

type ignoringFile struct {
	Desc       string `key:"#DESC"`
	updatePart `notation:"ignore"`
	Tests      []string `key:"#TEST"`
}

// An ignored part's lines are accepted unread, and its keys are known but not listed as read.
func TestDecodeHeaderAcceptsAnIgnoredPart(t *testing.T) {
	var f ignoringFile
	text := "#DESC: a tool\n#UPDATE: x bogus=1\n#UPDATE: x min='never closed\n#TEST: true\necho\n"
	warnings, err := DecodeHeader([]byte(text), &f)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("warnings = %v, err = %v", warnings, err)
	}
	if f.Desc != "a tool" || f.Updates != nil || len(f.Tests) != 1 {
		t.Errorf("read = %+v", f)
	}
	if got := Keys(f); !slices.Equal(got, []string{"#DESC", "#UPDATE", "#TEST"}) {
		t.Errorf("Keys = %v", got)
	}
	var described []string
	for _, h := range Describe(f) {
		described = append(described, h.Key)
	}
	live, _ := Names(f)
	for _, got := range [][]string{described, live} {
		if !slices.Equal(got, []string{"#DESC", "#TEST"}) {
			t.Errorf("listed = %v, want only what is read", got)
		}
	}
}

func TestDecodeHeaderPanicsOnABadNotationTag(t *testing.T) {
	for name, dst := range map[string]any{
		"on a field": &struct {
			Desc string `key:"#DESC" notation:"ignore"`
		}{},
		"another value": &struct {
			updatePart `notation:"skip"`
		}{},
		"a key read and ignored": &struct {
			Update     string `key:"#UPDATE"`
			updatePart `notation:"ignore"`
		}{},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			DecodeHeader(nil, dst)
		}()
	}
}
