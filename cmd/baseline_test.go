package cmd

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/runtime/runscript"
	"github.com/condatainer/condatainer/internal/settings"
	"github.com/condatainer/condatainer/internal/utils"
)

// A released name stays: it is still read, or it is declared renamed or retired.
//   - testdata/baseline/ lists the released names. It is written at the first stable release, with UPDATE_BASELINE=1.
//   - Once a list is there, a new name is added to it the same way.
func TestReleasedNamesStay(t *testing.T) {
	for kind, names := range map[string]func() (live, gone []string){
		"config": configNames,
		"build":  func() ([]string, []string) { return notation.Names(recipe.HeaderStruct()) },
		"run":    func() ([]string, []string) { return notation.Names(runscript.HeaderStruct()) },
		"helper": func() ([]string, []string) { return notation.Names(helperscript.HeaderStruct()) },
	} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join("testdata", "baseline", kind+".txt")
			live, gone := names()
			data, err := os.ReadFile(path)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			var listed []string
			if text := strings.TrimSpace(string(data)); text != "" {
				listed = strings.Split(text, "\n")
			}
			if os.Getenv("UPDATE_BASELINE") != "" {
				// A listed name is never dropped, so a retired one stays on record.
				listed = append(listed, live...)
				slices.Sort(listed)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(strings.Join(slices.Compact(listed), "\n")+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			if listed == nil {
				if utils.CompareVersions(config.Version, "1.0.0") >= 0 {
					t.Fatalf("%s is missing; write it with UPDATE_BASELINE=1", path)
				}
				t.Skip("no released names yet")
			}
			for _, problem := range checkBaseline(listed, live, gone) {
				t.Error(problem)
			}
		})
	}
}

// checkBaseline compares the released names with the ones read now and the ones accounted for.
// An option of a header that is accounted for is accounted for with it.
func checkBaseline(listed, live, gone []string) []string {
	var out []string
	for _, name := range listed {
		header, _, _ := strings.Cut(name, " ")
		if !slices.Contains(live, name) && !slices.Contains(gone, name) && !slices.Contains(gone, header) {
			out = append(out, name+" was released and is not read: declare it renamed or retired")
		}
	}
	for _, name := range live {
		if !slices.Contains(listed, name) {
			out = append(out, name+" is not listed: add it with UPDATE_BASELINE=1")
		}
	}
	return out
}

func configNames() (live, gone []string) {
	for _, k := range settings.Keys() {
		live = append(live, k.Name)
	}
	for _, a := range settings.AllAliases() {
		gone = append(gone, a.Old)
	}
	for _, r := range settings.RetiredKeys() {
		gone = append(gone, r.Name)
	}
	return live, gone
}

func TestCheckBaseline(t *testing.T) {
	listed := []string{"#DEP", "#DEP min=", "#OLD", "#OLD x=", "#GONE", "#LOST"}
	live := []string{"#DEP", "#DEP minimum="}
	gone := []string{"#DEP min=", "#OLD", "#GONE"}
	want := []string{
		"#LOST was released and is not read: declare it renamed or retired",
		"#DEP minimum= is not listed: add it with UPDATE_BASELINE=1",
	}
	if got := checkBaseline(listed, live, gone); !slices.Equal(got, want) {
		t.Errorf("problems = %q", got)
	}
}
