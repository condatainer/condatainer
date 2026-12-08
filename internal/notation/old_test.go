package notation

import (
	"testing"

	"github.com/condatainer/condatainer/internal/lifecycle"
)

type oldLine struct {
	Name    string   `part:",value"`
	Minimum string   `part:"minimum"`
	Values  []string `part:"values"`
	Strict  string   `part:"strict"`
}

type oldHeader struct {
	Dep  []oldLine `key:"#DEP"`
	Desc string    `key:"#DESC"`
	Kind string    `key:"#TYPE"`
}

var (
	gone  = lifecycle.Record{DeprecatedIn: "1.1.0", RetiredIn: "2.0.0"}
	aging = lifecycle.Record{DeprecatedIn: "1.3.0"}

	_ = Declare[oldHeader](Changes{
		{Name: "#SUMMARY", New: "#DESC", Record: gone},
		{Name: "#TYPE", Value: "data", New: "dataset", Record: aging},
	})
	_ = Declare[oldLine](Changes{
		{Name: "min", New: "minimum", Record: gone},
		{Name: "strict", Message: "delete it", Record: aging},
		{Name: "values", Value: "slow", New: "very slow", Record: aging},
	})
)

func TestRenameKeepsTheRestOfEachLine(t *testing.T) {
	old := lifecycle.Client
	lifecycle.Client = "1.5.0"
	t.Cleanup(func() { lifecycle.Client = old })

	for before, after := range map[string]string{
		"#SUMMARY:   a min= tool  ## min=1\n":      "#DESC:   a min= tool  ## min=1\n",
		"#TYPE:  Data ## kind\n":                   "#TYPE:  dataset ## kind\n",
		"#DEP: a min=1  min=2\n":                   "#DEP: a minimum=1  minimum=2\n",
		"#DEP: min min='1 2'\n":                    "#DEP: min minimum='1 2'\n",
		"#DEP: a values=slow,fast,\"slow\"\n":      "#DEP: a values='very slow',fast,\"very slow\"\n",
		"#DEP: a \\\r\n#   min=1 \\\r\n# x=slow\n": "#DEP: a \\\r\n#   minimum=1 \\\r\n# x=slow\n",
		"#DEP: a values=fast,\\\n#    slow\n":      "#DEP: a values=fast,\\\n#    'very slow'\n",
		"#DEP: a min=\\\n# 1\n":                    "#DEP: a minimum=\\\n# 1\n",
		"#DEP: a strict=yes\n":                     "#DEP: a strict=yes\n",
		"echo\n#SUMMARY: after the header\n":       "echo\n#SUMMARY: after the header\n",
	} {
		got := string(Rename([]byte(before), OldSpellings([]byte(before), oldHeader{})))
		if got != after {
			t.Errorf("%q: got %q, want %q", before, got, after)
		}
	}
}

func TestOldSpellingsSayWhatBecameOfEach(t *testing.T) {
	old := lifecycle.Client
	t.Cleanup(func() { lifecycle.Client = old })
	text := []byte("#DEP: a min=1 strict=yes\n")

	for client, want := range map[string][]Old{
		"1.5.0": {
			{Key: "#DEP", Line: 1, Message: "min= is deprecated since 1.1.0; use minimum= (retired in 2.0.0)"},
			{Key: "#DEP", Line: 1, Message: "strict= is deprecated since 1.3.0: delete it"},
		},
		"2.0.0": {
			{Key: "#DEP", Line: 1, Message: "min= was renamed to minimum= in 1.1.0 and retired in 2.0.0", Retired: true},
			{Key: "#DEP", Line: 1, Message: "strict= is deprecated since 1.3.0: delete it"},
		},
	} {
		lifecycle.Client = client
		got := OldSpellings(text, oldHeader{})
		if len(got) != len(want) {
			t.Fatalf("%s: got %+v", client, got)
		}
		for i, o := range got {
			o.edit = nil
			if o != want[i] {
				t.Errorf("%s: got %+v, want %+v", client, o, want[i])
			}
		}
	}
}
