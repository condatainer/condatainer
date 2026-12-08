package notation

import (
	"testing"

	"github.com/condatainer/condatainer/internal/lifecycle"
)

type addedDep struct {
	Name    string            `part:",value"`
	Min     string            `part:"min"`
	Version string            `part:"version"`
	Sort    string            `part:"sort"`
	Order   []string          `part:"order"`
	Slot    map[string]string `part:"slot.*"`
}

type addedFile struct {
	Deps  []addedDep `key:"#DEP"`
	Route string     `key:"#ROUTE"`
	Mount addedDep   `key:"#MOUNT"`
	Kind  string     `key:"#KIND"`
}

func addedIn(release string) lifecycle.Record { return lifecycle.Record{AddedIn: release} }

var _ = Declare[addedDep](Changes{
	{Name: "min", Record: addedIn("1.1.0")},
	{Name: "sort", Value: "natural", Record: addedIn("1.2.0")},
	{Name: "order", Value: "natural", Record: addedIn("1.2.0")},
	{Name: "v", New: "version", Record: lifecycle.Record{DeprecatedIn: "1.3.0"}},
	{Name: "slot", Record: addedIn("1.4.0")},
})

var _ = Declare[addedFile](Changes{
	{Name: "#ROUTE", Record: addedIn("1.5.0")},
	{Name: "#MOUNT", Record: addedIn("1.6.0")},
	{Name: "#KIND", Value: "model", Record: addedIn("1.7.0")},
	{Name: "#PATH", New: "#ROUTE", Record: lifecycle.Record{DeprecatedIn: "1.8.0"}},
})

func TestNewestAddition(t *testing.T) {
	for text, want := range map[string]string{
		"#DEP: a/1":                     "",
		"#DEP: a/1 min=1":               "1.1.0",
		"#DEP: a/1 sort=up":             "",
		"#DEP: a/1 sort=natural":        "1.2.0",
		"#DEP: a/1 order=up,natural":    "1.2.0",
		"#DEP: a/1 version=2":           "1.3.0", // the new spelling of a rename
		"#DEP: a/1 v=2":                 "",      // the old one needs nothing new
		"#DEP: a/1 slot.g=x":            "1.4.0",
		"#KIND: app":                    "",
		"#KIND: Model":                  "1.7.0",
		"#DEP: a/1 min=1\n#ROUTE: path": "1.8.0",
		"#MOUNT: a min=1":               "1.6.0",
		"#DEP: a/1\necho\n#ROUTE: path": "", // below the header block
	} {
		if got := NewestAddition([]byte(text+"\n"), addedFile{}, false); got != want {
			t.Errorf("%q = %q, want %q", text, got, want)
		}
	}
}

// Where an older client skips an unknown header, a new one counts for nothing and an old one's new option still does.
// The new name of a rename counts, since an older client read the old one.
func TestNewestAdditionPassesOverASkippableHeader(t *testing.T) {
	for text, want := range map[string]string{
		"#ROUTE: path":               "1.8.0",
		"#PATH: path":                "",
		"#MOUNT: a min=1":            "",
		"#KIND: model":               "1.7.0", // the header is old, so it is read and the value refused
		"#DEP: a/1 min=1\n#MOUNT: a": "1.1.0",
	} {
		if got := NewestAddition([]byte(text+"\n"), &addedFile{}, true); got != want {
			t.Errorf("%q = %q, want %q", text, got, want)
		}
	}
}
