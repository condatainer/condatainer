package module

import (
	"errors"
	"github.com/condatainer/condatainer/internal/artifact"
	"testing"
)

func TestNormalize(t *testing.T) {
	tests := []struct{ in, want string }{
		{"samtools/1.2", "samtools/1.2"},
		{"samtools=1.2", "samtools/1.2"},
		{"samtools--1.2", "samtools/1.2"},
		{"  samtools=1.2  ", "samtools/1.2"},
		{"samtools", "samtools"},
		{"star/2.7.11b@9f2c1ab4d3e8", "star/2.7.11b@9f2c1ab4d3e8"},
		{"grch38/star/2.7.11b/gencode47-101", "grch38/star/2.7.11b/gencode47-101"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := Normalize(tt.in); got != tt.want {
			t.Errorf("Normalize(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestParseDep(t *testing.T) {
	tests := []struct {
		raw  string
		want Dep
	}{
		{"samtools/1 min=1.10 max=1.25", Dep{Name: "samtools", Version: "1", Min: "1.10", Max: "1.25"}},
		{"samtools max=1.25", Dep{Name: "samtools", Max: "1.25"}},
		{"star/2.7.11b", Dep{Name: "star", Version: "2.7.11b"}},
		{"samtools", Dep{Name: "samtools"}},
		{"samtools min=1.10", Dep{Name: "samtools", Min: "1.10"}},
		{"r/4.4.3 type=os", Dep{Name: "r", Version: "4.4.3", Type: artifact.TypeOS}},
		{"samtools min=1.10 type=app", Dep{Name: "samtools", Min: "1.10", Type: artifact.TypeApp}},
		// A data dep: the last component is the version, so the name keeps two.
		{"grch38/genome/gencode", Dep{Name: "grch38/genome", Version: "gencode"}},
		// A template dep is unsubstituted until the parent expands.
		{"grch38/gtf-gencode/{{gencode_version}}", Dep{Name: "grch38/gtf-gencode", Version: "{{gencode_version}}"}},
	}
	for _, tt := range tests {
		got, err := ParseDep(tt.raw)
		if err != nil {
			t.Errorf("ParseDep(%q): %v", tt.raw, err)
			continue
		}
		if got != tt.want {
			t.Errorf("ParseDep(%q) = %+v, want %+v", tt.raw, got, tt.want)
		}
		if s := got.String(); s != tt.raw {
			t.Errorf("ParseDep(%q).String() = %q, want it back", tt.raw, s)
		}
	}
	if _, err := ParseDep("  "); err != ErrEmptyDep {
		t.Errorf("ParseDep(blank) error = %v, want ErrEmptyDep", err)
	}
}

func TestParseDepRefusesAnotherWord(t *testing.T) {
	for _, raw := range []string{"star optional=true", "star min=1 min=2", "star max=1 max=2", "star min=", "star max=", "star extra", "star type=os type=app"} {
		if _, err := ParseDep(raw); !errors.Is(err, ErrDepOption) {
			t.Errorf("ParseDep(%q) error = %v, want ErrDepOption", raw, err)
		}
	}
}

// type= is os, app or data, and a pin key leaves it out. A data version is not a release, so data takes no range.
func TestDepType(t *testing.T) {
	for _, raw := range []string{"r type=env", "r type=tool", "r type="} {
		if _, err := ParseDep(raw); !errors.Is(err, ErrDepType) {
			t.Errorf("ParseDep(%q) error = %v, want ErrDepType", raw, err)
		}
	}
	dep, err := ParseDep("r/4 max=4.5 type=app")
	if err != nil || dep.Key() != "r/4 max=4.5" {
		t.Errorf("Key() = %q, %v", dep.Key(), err)
	}
	if err := (Dep{Name: "ref", Min: "1", Type: artifact.TypeData}).CheckRange(); !errors.Is(err, ErrDepRange) {
		t.Errorf("type=data with min= = %v, want ErrDepRange", err)
	}
}

func TestDepSatisfies(t *testing.T) {
	// The version is a partial match, min= a floor, and max= a ceiling that admits its own family.
	ranged, _ := ParseDep("samtools/1 min=1.10 max=1.25")
	for version, want := range map[string]bool{"1.10": true, "1.22": true, "1.25": true, "1.25.3": true, "1.9": false, "1.26": false, "2.0": false} {
		if got := ranged.Satisfies(version); got != want {
			t.Errorf("%s.Satisfies(%q) = %v, want %v", ranged, version, got, want)
		}
	}

	// Unconstrained, full version: only the preferred version will do.
	pinned, _ := ParseDep("star/2.7.11b")
	if !pinned.Satisfies("2.7.11b") || pinned.Satisfies("2.7.11a") {
		t.Error("unconstrained dep should admit only its preferred version")
	}

	// Unconstrained, partial version: a dot-component prefix family match.
	partial, _ := ParseDep("openjdk/17")
	for _, tt := range []struct {
		version string
		want    bool
	}{
		{"17.0.18", true},
		{"17", true},
		{"170.0.0", false},
		{"17a.0.0", false},
		{"16.0.0", false},
	} {
		if got := partial.Satisfies(tt.version); got != tt.want {
			t.Errorf("%s.Satisfies(%q) = %v, want %v", partial, tt.version, got, tt.want)
		}
	}
}

// A leading v is not part of the number, and a bound admits only versions with its letters.
func TestDepSatisfiesLetteredVersions(t *testing.T) {
	for _, tt := range []struct {
		dep, version string
		want         bool
	}{
		{"adaflow/0", "v0.0.2", true},
		{"adaflow/v0", "0.0.2", true},
		{"adaflow min=0.0.1", "v0.0.2", true},
		{"adaflow min=0.0.5", "v0.0.2", false},
		{"adaflow max=1.0", "v0.0.2", true},
		{"adaflow max=1.0", "v1.0.3", true},
		{"fermi2 min=r190", "r204", true},
		{"fermi2 min=r190", "r190", true},
		{"fermi2 min=r190", "r170", false},
		{"fermi2 min=r190", "r1000", true},
		{"fermi2 max=r204", "r204", true},
		{"fermi2 max=r204", "r204.5", true},
		{"fermi2 max=r204", "r205", false},
		{"fermi2 min=r190 max=r204", "r190.1", true},
		{"fermi2 min=r190 max=r204", "r3000", false},
		{"fermi2 min=r190 max=r204", "v204", false},
		{"fermi2 max=r190", "r204", false},
		{"fermi2 min=999", "r204", false},
		{"fermi2 max=999", "r204", false},
		{"fermi2 min=r190", "999", false},
		{"samtools min=1.10", "1.9rc1", false},
		{"samtools max=1.10", "1.10rc1", true},
	} {
		dep, _ := ParseDep(tt.dep)
		if got := dep.Satisfies(tt.version); got != tt.want {
			t.Errorf("%s.Satisfies(%q) = %v, want %v", tt.dep, tt.version, got, tt.want)
		}
	}
}

// IsPathDep decides which grammar a declaration is read with, so its extension
// set has to be utils.IsOverlay's plus .sif — a running script's `#DEP: env.ext3`
// or `#DEP: base.sif` is a path there and must stay one here.
func TestIsPathDepCoversEveryOverlayExtension(t *testing.T) {
	for _, value := range []string{"env.img", "env.ext3", "x.sqf", "x.sqsh", "x.squashfs", "./a/b.SQF", "base.sif"} {
		if !IsPathDep(value) {
			t.Errorf("IsPathDep(%q) = false, want true", value)
		}
	}
	for _, value := range []string{"samtools/1.21", "grch38/genome/gencode", "star/2.7.11b min=2.3"} {
		if IsPathDep(value) {
			t.Errorf("IsPathDep(%q) = true, want false", value)
		}
	}
}

// A bound outside the version's family, or a floor above the ceiling, admits nothing and is refused.
func TestDepCheckRange(t *testing.T) {
	for raw, ok := range map[string]bool{
		"samtools/1 min=1.10 max=1.25": true,
		"samtools min=1.10 max=2":      true,
		"samtools/1.25 max=1.25.3":     true,
		"samtools/1.25 min=1.10":       false,
		"samtools/1 max=2":             false,
		"samtools min=1.30 max=1.25":   false,
		"fermi2 min=r190 max=r204":     true,
		"fermi2 min=r204 max=r190":     false,
		"fermi2 min=190 max=r204":      false,
		"fermi2 min=r190 max=204":      false,
	} {
		dep, _ := ParseDep(raw)
		if err := dep.CheckRange(); (err == nil) != ok || err != nil && !errors.Is(err, ErrDepRange) {
			t.Errorf("%s.CheckRange() = %v, want ok %v", raw, err, ok)
		}
	}
}
