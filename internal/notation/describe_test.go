package notation

import (
	"reflect"
	"testing"

	"github.com/condatainer/condatainer/internal/lifecycle"
)

type describedLine struct {
	Name  string            `part:",value" doc:"the name"`
	Min   string            `part:"min" doc:"the floor"`
	Quiet bool              `part:"quiet"`
	Count *int              `part:"count"`
	Of    Values            `part:"of"`
	Slots map[string]string `part:"slot.*"`
	Line  int               `part:",line"`
}

type describedFile struct {
	Desc  string          `key:"#DESC" doc:"what it is"`
	Lines []describedLine `key:"#DEP" doc:"what it needs"`
}

var _ = Declare[describedLine](Changes{{Name: "quiet", Record: lifecycle.Record{AddedIn: "1.2.0"}}})

var _ = Declare[describedFile](Changes{{Name: "#DEP", Record: lifecycle.Record{AddedIn: "1.1.0"}}})

func TestDescribe(t *testing.T) {
	got := Describe(describedFile{})
	want := []Header{
		{Key: "#DESC", Doc: "what it is"},
		{Key: "#DEP", Doc: "what it needs", Value: "the name", Repeats: true, Added: "1.1.0", Options: []Option{
			{Name: "min", Takes: "text", Doc: "the floor"},
			{Name: "quiet", Takes: "true or false", Added: "1.2.0"},
			{Name: "count", Takes: "whole number"},
			{Name: "of", Takes: "list"},
			{Name: "slot.<name>", Takes: "text"},
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Describe =\n%#v\nwant\n%#v", got, want)
	}
}
