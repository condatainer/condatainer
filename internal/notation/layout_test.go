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
