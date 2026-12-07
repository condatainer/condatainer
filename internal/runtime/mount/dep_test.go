package mount

import (
	"github.com/condatainer/condatainer/internal/artifact"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
)

// decodeLine decodes the one header of text into dst.
func decodeLine(t *testing.T, text string, dst any) error {
	t.Helper()
	annotations := notation.Scan([]byte("#!/bin/bash\n" + text + "\n"))
	if len(annotations) != 1 {
		t.Fatalf("%q: %d headers, want 1", text, len(annotations))
	}
	_, err := notation.Decode(annotations[0], dst)
	return err
}

func readRunDep(t *testing.T, text string) (DepLine, error) {
	t.Helper()
	var l RunDep
	if err := decodeLine(t, text, &l); err != nil {
		return DepLine{}, err
	}
	return l.Read()
}

// A run script's #DEP: is a name with its range, or an overlay file as written.
func TestRunDepReads(t *testing.T) {
	for text, want := range map[string]DepLine{
		"#DEP: samtools/1.22":                {Dep: module.Dep{Name: "samtools", Version: "1.22"}, Line: 2},
		"#DEP: samtools/1 min=1.10 max=1.25": {Dep: module.Dep{Name: "samtools", Version: "1", Min: "1.10", Max: "1.25"}, Line: 2},
		"#DEP: grch38/genome/gencode":        {Dep: module.Dep{Name: "grch38/genome", Version: "gencode"}, Line: 2},
		"#DEP: r/4.4.3 type=os":              {Dep: module.Dep{Name: "r", Version: "4.4.3", Type: artifact.TypeOS}, Line: 2},
		"#DEP: ./overlays/tools.sqf":         {Path: "./overlays/tools.sqf", Line: 2},
		"#DEP: /shared/vendor/reference.sqf": {Path: "/shared/vendor/reference.sqf", Line: 2},
	} {
		got, err := readRunDep(t, text)
		if err != nil || got != want {
			t.Errorf("%q = %+v, %v; want %+v", text, got, err, want)
		}
	}
}

// What a run script's #DEP: refuses, each naming its line.
func TestRunDepRefuses(t *testing.T) {
	for text, want := range map[string]string{
		"#DEP: samtools/1.22 min=1.10":     "min=1.10 is outside samtools/1.22",
		"#DEP: samtools min=1.30 max=1.25": "min=1.30 is above max=1.25",
		"#DEP: ./overlays/tools.sqf min=1": "an overlay file, which takes no min=, max= or type=",
		"#DEP: star/{version}":             "starts with '{'",
		"#DEP: samtools=1.22":              "'=' is not allowed",
		"#DEP: samtools optional=true":     "unknown option optional=",
		"#DEP: r type=env":                 "type=env is not os, app or data",
		"#DEP: ./tools.sqf type=app":       "an overlay file, which takes no min=, max= or type=",
		"#DEP: ref type=data min=1":        "type=data takes no min= or max=",
	} {
		_, err := readRunDep(t, text)
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "line 2") {
			t.Errorf("%q: err = %v, want %q on line 2", text, err, want)
		}
	}
}

// A helper's #DEP: also takes optional=true.
func TestHelperDepTakesOptional(t *testing.T) {
	var l HelperDep
	if err := decodeLine(t, "#DEP: igv/2.19.9 optional=true", &l); err != nil {
		t.Fatal(err)
	}
	got, err := l.Read()
	if err != nil || !got.Optional || got.Dep.NameVersion() != "igv/2.19.9" {
		t.Errorf("got %+v, %v; want an optional igv/2.19.9", got, err)
	}
}
