package notation

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"testing"
)

// cases are the rows testdata/cases.json holds. The cnt scripts that still read headers check themselves against the same file, so the two readers agree.
type cases struct {
	Scan []struct {
		Name        string `json:"name"`
		Text        string `json:"text"`
		Annotations []struct {
			Key   string `json:"key"`
			Value string `json:"value"`
			Note  string `json:"note"`
			Line  int    `json:"line"`
		} `json:"annotations"`
		BrokenLine int `json:"broken_line"` // the line whose continuation is broken, 0 for none
	} `json:"scan"`
	Words []struct {
		In    string   `json:"in"`
		Words []string `json:"words"`
		Error bool     `json:"error"`
	} `json:"words"`
	Values []struct {
		Text    string   `json:"text"`
		Entries []string `json:"entries"`
		Open    bool     `json:"open"`
		Error   bool     `json:"error"`
	} `json:"values"`
	Entries []struct {
		In      string   `json:"in"`
		Entries []string `json:"entries"`
	} `json:"entries"`
}

func readCases(t *testing.T) cases {
	t.Helper()
	data, err := os.ReadFile("testdata/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var c cases
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

// A header block scans to its annotations, with notes, continued lines and their line numbers.
func TestScan(t *testing.T) {
	for _, tc := range readCases(t).Scan {
		t.Run(tc.Name, func(t *testing.T) {
			got := Scan([]byte(tc.Text))
			if len(got) != len(tc.Annotations) {
				t.Fatalf("Scan = %#v, want %d annotations", got, len(tc.Annotations))
			}
			for i, w := range tc.Annotations {
				g := got[i]
				if g.Key != w.Key || g.Value != w.Value || g.Note != w.Note || g.Line != w.Line {
					t.Errorf("[%d] = %q %q %q line %d, want %q %q %q line %d", i, g.Key, g.Value, g.Note, g.Line, w.Key, w.Value, w.Note, w.Line)
				}
				if wantErr := g.Line == tc.BrokenLine; errors.Is(g.Err, ErrContinuation) != wantErr {
					t.Errorf("[%d] Err = %v, want ErrContinuation %v", i, g.Err, wantErr)
				}
			}
		})
	}
}

// A declaration splits into words at blanks, each as written, and a quote opens a span after a word's first = or after a comma that follows it.
func TestSplitWords(t *testing.T) {
	for _, tc := range readCases(t).Words {
		got, err := splitWords(tc.In)
		if (err != nil) != tc.Error || (err != nil && !errors.Is(err, ErrSyntax)) {
			t.Errorf("splitWords(%q) error = %v, want error %v", tc.In, err, tc.Error)
			continue
		}
		if !slices.Equal(got, tc.Words) {
			t.Errorf("splitWords(%q) = %q, want %q", tc.In, got, tc.Words)
		}
	}
}

// A list splits at the commas outside quotes, and a quoted entry loses its quotes.
func TestListEntries(t *testing.T) {
	for _, tc := range readCases(t).Entries {
		if got := listEntries(tc.In); !slices.Equal(got, tc.Entries) {
			t.Errorf("listEntries(%q) = %q, want %q", tc.In, got, tc.Entries)
		}
	}
}

// A value list keeps the order written, and `first..last` counts through whole numbers in the direction written.
// An entry with a dash is one value. A range that is not of whole numbers, or a list of too many values, is refused.
func TestValues(t *testing.T) {
	for _, tc := range readCases(t).Values {
		var v Values
		err := v.UnmarshalText([]byte(tc.Text))
		if tc.Error {
			if !errors.Is(err, ErrValue) {
				t.Errorf("Values(%q) error = %v, want ErrValue", tc.Text, err)
			}
			continue
		}
		want := Values{List{Entries: tc.Entries, Open: tc.Open}}
		if err != nil || !reflect.DeepEqual(v, want) {
			t.Errorf("Values(%q) = %#v, %v; want %#v", tc.Text, v, err, want)
		}
	}
}
