package notation

import (
	"errors"
	"testing"
)

// An unquoted value runs to the first ##, keeps its inner blanks, and loses the blanks at its ends.
func TestAssignmentReadsAnUnquotedValue(t *testing.T) {
	for line, want := range map[string][3]string{
		`A=x`:                    {"A", "x", ""},
		`A = has space`:          {"A", "has space", ""},
		`A=x ## a note`:          {"A", "x", "a note"},
		`A=x## a note`:           {"A", "x", "a note"},
		`A=http://h/#frag##note`: {"A", "http://h/#frag", "note"},
		`A=`:                     {"A", "", ""},
		`A= ## only a note`:      {"A", "", "only a note"},
		`A=it's here`:            {"A", "it's here", ""},
		`A=a=b`:                  {"A", "a=b", ""},
	} {
		name, value, note, ok, err := Assignment(line)
		if got := [3]string{name, value, note}; got != want || !ok || err != nil {
			t.Errorf("%q: got %q ok=%v err=%v, want %q", line, got, ok, err, want)
		}
	}
}

// A quote after = holds the whole value: a ## inside is text, a doubled quote is one, and either kind holds the other.
func TestAssignmentReadsAQuotedValue(t *testing.T) {
	for line, want := range map[string][3]string{
		`A="say ## hi"`:          {"A", "say ## hi", ""},
		`A='say ## hi' ## note`:  {"A", "say ## hi", "note"},
		`A = " x "`:              {"A", " x ", ""},
		`A='it''s here'`:         {"A", "it's here", ""},
		`A="it's"`:               {"A", "it's", ""},
		`A='say "hi"'`:           {"A", `say "hi"`, ""},
		`A=''`:                   {"A", "", ""},
		`A="$HOME \n"`:           {"A", `$HOME \n`, ""},
		`A="{prefix}/x" ## note`: {"A", "{prefix}/x", "note"},
	} {
		name, value, note, ok, err := Assignment(line)
		if got := [3]string{name, value, note}; got != want || !ok || err != nil {
			t.Errorf("%q: got %q ok=%v err=%v, want %q", line, got, ok, err, want)
		}
	}
}

func TestAssignmentRefusesAQuoteThatDoesNotFit(t *testing.T) {
	for _, line := range []string{`A="never closes`, `A='x'y`, `A="x" "y"`} {
		if _, _, _, ok, err := Assignment(line); !ok || !errors.Is(err, ErrSyntax) {
			t.Errorf("%q: ok=%v err=%v, want ErrSyntax", line, ok, err)
		}
	}
}

func TestAssignmentIsNotALineWithoutEquals(t *testing.T) {
	for _, line := range []string{"", "BAD /oops", "unset A"} {
		if _, _, _, ok, err := Assignment(line); ok || err != nil {
			t.Errorf("%q: ok=%v err=%v, want neither", line, ok, err)
		}
	}
}
