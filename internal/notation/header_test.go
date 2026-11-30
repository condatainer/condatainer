package notation

import (
	"errors"
	"slices"
	"strings"
	"testing"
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
	if err := DecodeHeader([]byte(text), &f); err != nil {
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

// A key with no field is refused unless passed over, a one-line key written twice is refused, and every problem is reported.
func TestDecodeHeaderRefusesWhatItDoesNotRead(t *testing.T) {
	var f headerFile
	text := "#DEPS: a/1\n#DESC: one\n#DESC: two\n#NCPU: 4\n#DEP: a/1 bogus=1\n"
	err := DecodeHeader([]byte(text), &f, "#NCPU")
	for _, want := range []string{"#DEPS on line 1: invalid header: it is not read here", "#DESC on line 3: invalid header: it is written on line 2 too", "#DEP on line 5: invalid option"} {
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
	_ = DecodeHeader([]byte("#NCPU: 4\n"), &bad)
}
