package notation

import (
	"reflect"
	"strings"
	"testing"
)

// Pieces and JoinPieces give back the text, and a quoted span is one word.
func TestPiecesRoundTrip(t *testing.T) {
	for _, rest := range []string{
		" samtools/1  min=1.10",
		"\tx desc='it''s ## not a note'   values=a,b ## note  ",
		"",
		"   ",
		" a=b ##",
	} {
		words, pad, note, err := Pieces(rest)
		if err != nil {
			t.Fatalf("%q: %v", rest, err)
		}
		if got := JoinPieces(words, pad, note); got != rest {
			t.Errorf("%q came back as %q", rest, got)
		}
	}
	words, _, note, _ := Pieces(" x desc='a b' values=1,2 ## n")
	if !reflect.DeepEqual(words, []string{"x", "desc='a b'", "values=1,2"}) || note != "## n" {
		t.Errorf("words = %q, note = %q", words, note)
	}
	if _, _, _, err := Pieces(" x desc='never closed"); err == nil {
		t.Error("an unclosed quote was accepted")
	}
}

// A header's continued lines are joined, and Lead is the start of its first line.
func TestLayouts(t *testing.T) {
	lines := strings.Split("#!/bin/bash\n  #PH: v \\\n#   values=1,2\n#DESC: d\necho", "\n")
	got := Layouts(lines)
	if len(got) != 2 {
		t.Fatalf("layouts = %+v", got)
	}
	if h := got[0]; h.Key != "#PH" || h.Lead != "  #PH:" || h.Rest != " v values=1,2" || h.First != 1 || h.Last != 2 {
		t.Errorf("first = %+v", h)
	}
	if h := got[1]; h.Key != "#DESC" || h.First != 3 || h.Last != 3 {
		t.Errorf("second = %+v", h)
	}
}

// A backslash after a note joins nothing. It is reported only where a comment line below would be lost.
func TestNoteWraps(t *testing.T) {
	for text, line := range map[string]int{
		"#DEP: a ## why \\\n#   max=2\n":               1,
		"#DEP: a \\\r\n#   ## why \\\r\n#   max=2\r\n": 2,
		"#DEP: a ## why \\\n#DEP: b\n":                 0,
		"#DEP: a ## why \\\n\n# note\n":                0,
		"#DEP: a ## why \\\necho\n":                    0,
		"## why \\\n#   max=2\n":                       0,
		"#DEP: a \\\n#   max=2\n":                      0,
	} {
		got := NoteWraps([]byte(text))
		if (line == 0 && len(got) != 0) || (line != 0 && (len(got) != 1 || got[0].Line != line || got[0].Key != "#DEP")) {
			t.Errorf("NoteWraps(%q) = %+v, want line %d", text, got, line)
		}
	}
}
