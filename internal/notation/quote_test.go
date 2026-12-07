package notation

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

type quotedLine struct {
	Name   string   `part:",value"`
	Desc   string   `part:"desc"`
	Env    []string `part:"env"`
	Values Values   `part:"values"`
}

func decodeQuoted(text string) (quotedLine, error) {
	var d quotedLine
	_, err := Decode(Scan([]byte("#X: " + text + "\n"))[0], &d)
	return d, err
}

// A double quote reads as a single one does, the other kind is text inside it, and nothing expands.
func TestDecodeReadsEitherQuote(t *testing.T) {
	for text, want := range map[string]string{
		`a desc="IGV version"`: "IGV version",
		`a desc="it's fine"`:   "it's fine",
		`a desc='the "main"'`:  `the "main"`,
		`a desc="say ""hi"""`:  `say "hi"`,
		`a desc="$HOME \n"`:    `$HOME \n`,
		`a desc=it's`:          "it's",
		`a desc='say ""hi""'`:  `say ""hi""`,
	} {
		if d, err := decodeQuoted(text); err != nil || d.Desc != want {
			t.Errorf("%q: desc = %q, err = %v, want %q", text, d.Desc, err, want)
		}
	}
}

// A quote wraps one entry of a list or the whole of a value, and what is inside is text.
func TestDecodeReadsQuotedEntries(t *testing.T) {
	d, err := decodeQuoted("a env='A B',C values='1 x','2,3',4 desc='a, b'")
	if err != nil || !slices.Equal(d.Env, []string{"A B", "C"}) || !slices.Equal(d.Values.Entries, []string{"1 x", "2,3", "4"}) || d.Desc != "a, b" {
		t.Errorf("d = %+v, err = %v", d, err)
	}
}

func TestDecodeRefusesAQuoteOrBlankThatDoesNotFit(t *testing.T) {
	for text, want := range map[string]struct {
		err  error
		text string
	}{
		"a values=1, 2":   {ErrValue, "values= has a blank after a comma; a list is written with none"},
		"a values=1,":     {ErrValue, "has an empty entry"},
		"a desc='a',b":    {ErrSyntax, "text follows the closing quote"},
		"a desc=a,'b c'":  {ErrSyntax, "quote the whole value"},
		"a values=1,'b c": {ErrSyntax, "never closes"},
		"a values=''":     {ErrOption, "values= has no value"},
		`a desc=""`:       {ErrOption, "desc= has no value"},
	} {
		if _, err := decodeQuoted(text); !errors.Is(err, want.err) || !strings.Contains(err.Error(), want.text) {
			t.Errorf("%q: err = %v, want %q", text, err, want.text)
		}
	}
}
