package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/lifecycle"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/runtime/runscript"
	"github.com/condatainer/condatainer/internal/settings"
)

// A config key, header, option or value is turned into a retired one once the client reaches its RetiredIn.
func TestNoNameOutlivesItsRetiredIn(t *testing.T) {
	if config.Version == "" || strings.Contains(config.Version, "dev") {
		t.Skip("a development build")
	}
	for _, a := range settings.AllAliases() {
		if a.Retired(config.Version) {
			t.Errorf("%s should have been retired in %s", a.Old, a.RetiredIn)
		}
	}
	for _, k := range settings.Keys() {
		if d := k.Deprecation(); d != nil && d.Retired(config.Version) {
			t.Errorf("%s should have been retired in %s", k.Name, d.RetiredIn)
		}
	}
	for _, table := range notation.AllChanges() {
		for _, problem := range outlived(table.Changes, config.Version) {
			t.Errorf("%s: %s", table.Type, problem)
		}
	}
}

// outlived lists the entries of a table that version has reached the retirement of. A retired entry stays.
func outlived(c notation.Changes, version string) []string {
	var out []string
	check := func(name string, r lifecycle.Record) {
		if r.Retired(version) {
			out = append(out, fmt.Sprintf("%s should have been retired in %s", name, r.RetiredIn))
		}
	}
	for _, r := range c.Renamed {
		check(r.Old, r.Record)
	}
	for _, d := range c.Deprecated {
		check(d.Name, d.Record)
	}
	for _, v := range c.Values {
		check(v.Option+"="+v.Old, v.Record)
	}
	return out
}

func TestOutlived(t *testing.T) {
	due := lifecycle.Record{DeprecatedIn: "1.0.0", RetiredIn: "2.0.0"}
	c := notation.Changes{
		Renamed:    []notation.Rename{{Old: "min", New: "minimum", Record: due}},
		Deprecated: []notation.Deprecation{{Name: "loose", Record: lifecycle.Record{DeprecatedIn: "1.0.0"}}},
		Retired:    []notation.Retirement{{Name: "strict", Record: lifecycle.Record{RetiredIn: "1.0.0"}}},
		Values:     []notation.ValueRename{{Option: "sort", Old: "desc", New: "down", Record: due}},
	}
	if got := outlived(c, "1.9.0"); len(got) != 0 {
		t.Errorf("before the release: %q", got)
	}
	want := []string{"min should have been retired in 2.0.0", "sort=desc should have been retired in 2.0.0"}
	if got := outlived(c, "2.0.0"); !slices.Equal(got, want) {
		t.Errorf("at the release: %q", got)
	}
}

// depKind is what one kind's #DEP: reads, old names included, and its table.
type depKind struct {
	options []string
	changes notation.Changes
}

func depKindOf(header any) depKind {
	live, gone := notation.Names(header)
	out := depKind{changes: notation.ChangesOf(header, "#DEP")}
	for _, name := range append(live, gone...) {
		if option, ok := strings.CutPrefix(name, "#DEP "); ok {
			out.options = append(out.options, strings.TrimSuffix(option, "="))
		}
	}
	return out
}

// An option that several kinds of #DEP: read is renamed in all of them or in none, and so are its values.
// A deprecation and a retirement may be one kind's own.
func TestDepRenamesAgreeAcrossKinds(t *testing.T) {
	for _, problem := range depDrift(map[string]depKind{
		"build":  depKindOf(recipe.HeaderStruct()),
		"run":    depKindOf(runscript.HeaderStruct()),
		"helper": depKindOf(helperscript.HeaderStruct()),
	}) {
		t.Error(problem)
	}
}

// depDrift lists each option whose renames differ between two kinds that read it.
func depDrift(kinds map[string]depKind) []string {
	renames := func(c notation.Changes, option string) string {
		var out []string
		for _, r := range c.Renamed {
			if r.Old == option {
				out = append(out, fmt.Sprint(r))
			}
		}
		for _, v := range c.Values {
			if v.Option == option {
				out = append(out, fmt.Sprint(v))
			}
		}
		slices.Sort(out)
		return strings.Join(out, ";")
	}
	byOption := map[string]map[string]bool{}
	for _, k := range kinds {
		for _, option := range k.options {
			if byOption[option] == nil {
				byOption[option] = map[string]bool{}
			}
			byOption[option][renames(k.changes, option)] = true
		}
	}
	var out []string
	for option, seen := range byOption {
		if len(seen) > 1 {
			out = append(out, fmt.Sprintf("#DEP %s= is renamed differently between kinds", option))
		}
	}
	slices.Sort(out)
	return out
}

func TestDepDrift(t *testing.T) {
	rename := notation.Changes{Renamed: []notation.Rename{{Old: "min", New: "minimum", Record: lifecycle.Record{DeprecatedIn: "1.3.0"}}}}
	if got := depDrift(map[string]depKind{
		"run":    {options: []string{"minimum", "min"}, changes: rename},
		"helper": {options: []string{"minimum", "min", "optional"}, changes: rename},
	}); len(got) != 0 {
		t.Errorf("the same rename drifted: %q", got)
	}
	got := depDrift(map[string]depKind{
		"run":    {options: []string{"minimum", "min"}, changes: rename},
		"helper": {options: []string{"min"}},
	})
	if !slices.Equal(got, []string{"#DEP min= is renamed differently between kinds"}) {
		t.Errorf("drift = %q", got)
	}
	if depKindOf(runscript.HeaderStruct()).options == nil {
		t.Error("a run script's #DEP: has no options")
	}
}

// Each reader names its kind of file, so a header it does not read is refused by that name and this release.
func TestEachReaderNamesItsKind(t *testing.T) {
	for _, tc := range []struct {
		header any
		kind   string
	}{
		{recipe.HeaderStruct(), "build recipe"},
		{runscript.HeaderStruct(), "run script"},
		{helperscript.HeaderStruct(), "helper"},
	} {
		dst := reflect.New(reflect.TypeOf(tc.header)).Interface()
		_, err := notation.DecodeHeader([]byte("#FOO: bar\n"), dst)
		want := "#FOO: is not a " + tc.kind + " header in CondaTainer " + config.Version
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want it to contain %q", tc.kind, err, want)
		}
	}
}

// Every reader reports a file for a newer client by that alone, and a local build reads on and finds the rest.
func TestEachReaderChecksTheMinimumFirst(t *testing.T) {
	old := lifecycle.Client
	t.Cleanup(func() { lifecycle.Client = old })
	text := []byte("#!/bin/bash\n#FOO: bar\n#DEP: a/1 bogus=1\n#MIN_VERSION: 9.0\necho \"$CNT_BUILD_PREFIX\"\n")
	readers := map[string]func() error{
		"build":  func() error { _, err := recipe.Parse("a/1", bytes.NewReader(text)); return err },
		"run":    func() error { _, err := runscript.Parse("job.sh", text); return err },
		"helper": func() error { _, err := helperscript.Parse("svc", text); return err },
	}
	for kind, read := range readers {
		lifecycle.Client = "1.1.0"
		err := read()
		if !errors.Is(err, notation.ErrNewer) || strings.Contains(err.Error(), "bogus") || strings.Contains(err.Error(), "#FOO") ||
			!strings.Contains(err.Error(), ":4: #MIN_VERSION: needs CondaTainer 9.0 or newer; this is 1.1.0") {
			t.Errorf("%s: err = %v, want the version problem alone", kind, err)
		}
		lifecycle.Client = "1.1.0+abc"
		if err := read(); err == nil || errors.Is(err, notation.ErrNewer) || !strings.Contains(err.Error(), "bogus") {
			t.Errorf("%s: err = %v, want a local build to read on", kind, err)
		}
	}
}
