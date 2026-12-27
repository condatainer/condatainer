package recipe

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/notation"
)

// #PH: keeps its values in the order written, expands a range as written, and records default= and sort=, whose order it does not check.
func TestParseReadsAnAxis(t *testing.T) {
	r, err := Parse("recipes/tool-template", strings.NewReader("#!/bin/bash\n#PH: v values=2.1,10.0,3..1,* default=10.0 sort=down\n#TARGET: tool/{{v}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	seen := r.Entry.ForArch("amd64")
	if want := []string{"2.1", "10.0", "3", "2", "1", "*"}; !slices.Equal(seen.PH["v"], want) {
		t.Errorf("PH[v] = %v, want %v", seen.PH["v"], want)
	}
	if seen.PHDefault["v"] != "10.0" {
		t.Errorf("PHDefault[v] = %q, want 10.0", seen.PHDefault["v"])
	}
	if got := r.Axes["v"][0].Sort; got != notation.SortDown {
		t.Errorf("Sort = %q, want desc", got)
	}
}

// A #PH: line that breaks a rule of its own is refused on its line.
func TestParseRefusesABadAxis(t *testing.T) {
	for text, want := range map[string]string{
		"#PH: prefix values=1\n":             "filled when the image is loaded",
		"#PH: v\n":                           "values= is required",
		"#PH: kmer-length values=1\n":        "not an axis name",
		"#PH: 2bit values=1\n":               "not an axis name",
		"#PH: v values=1,2 default=3\n":      "default=3 is not one of the values",
		"#PH: v values=1\n#PH: v values=2\n": "declared on line 2 too",
		"#PH: v values=1.0>\n":               "'>' is not allowed",
		"#PH: v values=1|2\n":                "'|' is not allowed",
		"#PH: v values=1,1\n":                "twice",
		"#PH: v values=1 colour=red\n":       "colour",
		"#PH: v values=1 sort=newest\n":      "the values are up and down",
	} {
		_, err := Parse("recipes/tool-template", strings.NewReader("#!/bin/bash\n"+text+"#TARGET: tool/{{v}}\n"))
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want ErrInvalid containing %q", text, err, want)
		}
	}
}

// perArchTemplate offers 10.1.0 on amd64 only, and 12.0.1 on both machines.
const perArchTemplate = `#!/bin/bash
#TARGET: tool/{{version}}
#INPUT: pkg arch=amd64 url=https://example.org/tool-{{version}}-x86_64.tar.gz
#INPUT: pkg arch=arm64 url=https://example.org/tool-{{version}}-aarch64.tar.gz
#PH: version arch=amd64 values=12.0.1,10.1.0 default=10.1.0
#PH: version arch=arm64 values=12.0.1
`

// A #PH: with arch= keeps a list and a default= for each machine, and a machine sees its own.
func TestParseReadsAnAxisPerArch(t *testing.T) {
	r, err := Parse("recipes/tool-template", strings.NewReader(perArchTemplate))
	if err != nil {
		t.Fatal(err)
	}
	if !r.IsTemplate || len(r.Axes["version"]) != 2 {
		t.Errorf("IsTemplate = %v, Axes = %+v; want a template with a line per machine", r.IsTemplate, r.Axes)
	}
	amd, arm := r.Entry.ForArch("amd64"), r.Entry.ForArch("arm64")
	if !slices.Equal(amd.PH["version"], []string{"12.0.1", "10.1.0"}) || amd.PHDefault["version"] != "10.1.0" {
		t.Errorf("amd64 sees %v default %q", amd.PH["version"], amd.PHDefault["version"])
	}
	if !slices.Equal(arm.PH["version"], []string{"12.0.1"}) || arm.PHDefault["version"] != "" {
		t.Errorf("arm64 sees %v default %q", arm.PH["version"], arm.PHDefault["version"])
	}
}

// noarch is the content, and arch= on #PH: is which machines can build a version, so a noarch recipe takes a list per machine and stays noarch.
func TestParseReadsAnAxisPerArchOnNoarch(t *testing.T) {
	text := "#!/bin/bash\n#TARGET: tool/{{v}}\n#INPUT: jar arch=noarch url=https://example.org/tool-{{v}}.jar\n#PH: v arch=amd64 values=2,1\n#PH: v arch=arm64 values=1\n"
	r, err := Parse("recipes/tool-template", strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	if !r.Noarch() || !slices.Equal(r.Entry.ForArch("arm64").PH["v"], []string{"1"}) {
		t.Errorf("Arch = %v, arm64 sees %v; want noarch, with arm64 offered 1 only", r.Arch, r.Entry.ForArch("arm64").PH["v"])
	}
}

// An axis repeats only for other machines, and its arch= lines cover exactly the machines the recipe builds for.
func TestParseRefusesABadAxisPerArch(t *testing.T) {
	both := "#INPUT: pkg arch=amd64,arm64 url=https://example.org/tool.tar.gz\n"
	for text, want := range map[string]string{
		both + "#PH: v arch=noarch values=1\n":                                                     "written without arch=",
		both + "#PH: v values=1\n#PH: v arch=amd64 values=2\n":                                     "stands alone",
		both + "#PH: v arch=amd64,arm64 values=1\n#PH: v arch=amd64 values=2\n":                    "declared for amd64 on line 3 too",
		"#INPUT: pkg arch=amd64 url=https://example.org/tool.tar.gz\n#PH: v arch=arm64 values=1\n": "no #INPUT: line builds for it",
		"#PH: v arch=amd64,arm64 values=1\n#PH: w arch=amd64 values=1\n":                           "w has no line for arm64, which another #PH: line is written for",
		both + "#PH: v arch=amd64 values=1\n":                                                      "has no line for arm64",
		"#INPUT: jar arch=noarch url=https://example.org/tool.jar\n#PH: v arch=amd64 values=1\n":   "has no line for arm64",
	} {
		_, err := Parse("recipes/tool-template", strings.NewReader("#!/bin/bash\n"+text+"#TARGET: tool/{{v}}\n"))
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want ErrInvalid containing %q", text, err, want)
		}
	}
}

// Without #INPUT: lines, the #PH: lines written with arch= decide where the recipe builds.
func TestParseTakesItsArchFromPHWithoutSources(t *testing.T) {
	for text, want := range map[string][]Arch{
		"#PH: v values=1\n": nil,
		"#PH: v arch=amd64 values=2,1\n#PH: v arch=arm64 values=1\n":               {ArchAMD64, ArchARM64},
		"#PH: v arch=amd64 values=1\n":                                             {ArchAMD64},
		"#TARGET: tool/{{v}}/{{w}}\n#PH: v arch=amd64 values=1\n#PH: w values=x\n": {ArchAMD64},
	} {
		if !strings.Contains(text, "#TARGET:") {
			text += "#TARGET: tool/{{v}}\n"
		}
		r, err := Parse("recipes/tool-template", strings.NewReader("#!/bin/bash\n"+text))
		if err != nil {
			t.Errorf("%q: %v", text, err)
			continue
		}
		if !slices.Equal(r.Arch, want) {
			t.Errorf("%q: Arch = %v, want %v", text, r.Arch, want)
		}
	}
}
