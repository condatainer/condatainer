package mount

import (
	"github.com/condatainer/condatainer/internal/artifact"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/runtime/mount/mounttest"
)

// image packs a .sqf with a runtime document and the files under its prefix, as a build does.
func image(t *testing.T, name string, env []meta.EnvVar, files ...string) string {
	t.Helper()
	return mounttest.Image(t, t.TempDir(), name, env, files...)
}

func resolved(name string, path string, env, bin []string) Resolved {
	return Resolved{Binding: Binding{Decl: Decl{Name: name, Env: env, Bin: bin}}, Path: path}
}

func TestCheckEnvReadsTheRuntimeDocument(t *testing.T) {
	img := image(t, "grch38/genome/gencode", []meta.EnvVar{{Key: "GENOME_FASTA", Value: "{prefix}/g.fa"}})

	name, err := Check(resolved("genome", img, []string{"GENOME_FASTA"}, nil))
	if err != nil || name != "grch38/genome/gencode" {
		t.Fatalf("name = %q, err = %v, want the overlay's exact name", name, err)
	}
	_, err = Check(resolved("genome", img, []string{"GENOME_FASTA", "GENOME_FAI"}, nil))
	if err == nil || !strings.Contains(err.Error(), `slot "genome": grch38/genome/gencode does not export GENOME_FAI`) {
		t.Fatalf("err = %v, want the missing variable named", err)
	}
}

func TestCheckBinLooksInThePrefixBin(t *testing.T) {
	img := image(t, "trim-galore/2.3.0", []meta.EnvVar{{Key: "PATH", Value: "{prefix}/extra:$PATH"}},
		"bin/trim_galore", "extra/helper")

	if _, err := Check(resolved("trimmer", img, nil, []string{"trim_galore"})); err != nil {
		t.Fatalf("a command in <prefix>/bin: %v", err)
	}
	// A recorded PATH puts nothing on PATH.
	_, err := Check(resolved("trimmer", img, nil, []string{"helper"}))
	if err == nil || !strings.Contains(err.Error(), "puts no helper on PATH") {
		t.Fatalf("err = %v, want the missing command named", err)
	}
}

// A path is looked for where it says, which is how a slot asks an os overlay for a command.
func TestCheckBinTakesAnAbsolutePath(t *testing.T) {
	img := mounttest.OS(t, t.TempDir(), "ubuntu24/r/4.4.3", "usr/bin/R")

	if _, err := Check(resolved("r", img, nil, []string{"/usr/bin/R"})); err != nil {
		t.Fatalf("a path the overlay holds: %v", err)
	}
	_, err := Check(resolved("r", img, nil, []string{"/usr/bin/Rscript"}))
	if err == nil || !strings.Contains(err.Error(), "ubuntu24/r/4.4.3 has no /usr/bin/Rscript") {
		t.Fatalf("err = %v, want the missing path named", err)
	}
	// A bare name is only looked for under a prefix, which an os overlay has not.
	if _, err := Check(resolved("r", img, nil, []string{"R"})); err == nil {
		t.Error("a bare name passed in an overlay with no prefix")
	}
}

func TestCheckNothingDeclaredReadsNothingButTheName(t *testing.T) {
	img := image(t, "star/2.7.11b", nil)
	if name, err := Check(resolved("index", img, nil, nil)); err != nil || name != "star/2.7.11b" {
		t.Fatalf("name = %q, err = %v", name, err)
	}
}

func TestCollisionsRefusesAVariableTwoSlotsExportDifferently(t *testing.T) {
	a := image(t, "a/genome", []meta.EnvVar{{Key: "REF", Value: "{prefix}/a.fa"}})
	b := image(t, "b/genome", []meta.EnvVar{{Key: "REF", Value: "{prefix}/b.fa"}})
	err := Collisions([]Resolved{resolved("one", a, []string{"REF"}, nil), resolved("two", b, []string{"REF"}, nil)})
	if err == nil || !strings.Contains(err.Error(), `slots "one" and "two" both export REF with different values: a/genome and b/genome`) {
		t.Fatalf("err = %v, want both overlays named", err)
	}
	// A variable only one slot lists is not a collision.
	if err := Collisions([]Resolved{resolved("one", a, []string{"REF"}, nil), resolved("two", b, nil, nil)}); err != nil {
		t.Errorf("one slot listing the variable: %v", err)
	}
}

// A slot with type= takes an overlay of that type, and offers only those.
func TestCheckType(t *testing.T) {
	img := image(t, "star/2.7.11b", nil)
	d := Decl{Name: "star", Type: artifact.TypeApp}
	_, err := Check(Resolved{Binding: Binding{Decl: d}, Path: img})
	if err == nil || !strings.Contains(err.Error(), `slot "star" takes type=app, and star/2.7.11b is type=data`) {
		t.Fatalf("err = %v", err)
	}

	app := mounttest.App(t, t.TempDir(), "star/2.7.11b", nil, "bin/STAR")
	d = Decl{Name: "star", Type: artifact.TypeApp, Bin: []string{"STAR"}}
	if got := Options(d, map[string][]string{"star/2.7.11b": {img, app}}); !slices.Equal(got, []string{"star/2.7.11b"}) {
		t.Errorf("Options = %v, want the copy of the slot's type to answer", got)
	}
}
