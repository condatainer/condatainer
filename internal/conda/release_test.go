package conda

import (
	"errors"
	"slices"
	"testing"

	"github.com/condatainer/condatainer/internal/module"
)

func TestRelease(t *testing.T) {
	numbered := []string{"2.0", "1.24.0", "1.22.1", "1.22", "1.9"}
	lettered := []string{"r204", "r190", "r170"}
	early := []string{"2.6.0rc1", "2.5.1.dev3", "2.5.0b2", "2.5.0", "2.4.1b", "2.4.1"}
	for _, tc := range []struct {
		dep      string
		versions []string
		want     string // "" is a miss
	}{
		{"samtools", numbered, "2.0"},
		{"samtools/1", numbered, "1.24.0"},
		{"samtools/1.22", numbered, "1.22"},
		{"samtools/1.22.1", numbered, "1.22.1"},
		{"samtools/1 max=1.23", numbered, "1.22.1"},
		{"samtools/1.22 min=1.10", numbered, "1.22"},
		{"samtools/1.22 min=1.22 max=1.22", numbered, "1.22"},
		{"samtools/1 max=1.22", numbered, "1.22.1"},
		{"samtools/1.22 min=1.23", numbered, ""},
		{"samtools min=1.10 max=1.23", numbered, "1.22.1"},
		{"samtools/3", numbered, ""},
		{"samtools/1.30", numbered, ""},
		{"samtools min=3", numbered, ""},
		{"fermi2", lettered, ""},
		{"fermi2/r2", lettered, ""},
		{"fermi2/r204", lettered, "r204"},
		{"fermi2 min=r190", lettered, "r204"},
		{"fermi2 max=r190", lettered, "r190"},
		{"fermi2 min=r999", lettered, ""},
		{"fermi2 min=190", lettered, ""},
		{"adaflow", []string{"v0.0.2", "v0.0.1"}, "v0.0.2"},
		{"adaflow/1", []string{"v0.0.2", "v0.0.1"}, ""},
		{"samtools", nil, ""},
		{"numpy", early, "2.5.0"},
		{"numpy/2.5", early, "2.5.0"},
		{"numpy/2.4", early, "2.4.1b"},
		{"numpy/2.6", early, "2.6.0rc1"},
		{"numpy/2.5.0b2", early, "2.5.0b2"},
		{"numpy min=2.5.1", early, "2.6.0rc1"},
		{"foldseek", []string{"11.b853a93", "10.941cd33"}, "11.b853a93"},
	} {
		dep, err := module.ParseDep(tc.dep)
		if err != nil {
			t.Fatalf("%s: %v", tc.dep, err)
		}
		got, err := Release(dep, tc.versions)
		if tc.want == "" {
			if !errors.Is(err, ErrNoRelease) {
				t.Errorf("Release(%s) = %q, %v; want ErrNoRelease", tc.dep, got, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("Release(%s) = %q, %v; want %q", tc.dep, got, err, tc.want)
		}
	}
}

// Conda is one more pool: the same list in an installed pool completes to the same version.
func TestPoolAnswersAsAnInstalledPool(t *testing.T) {
	versions := []string{"2.0", "1.24.0", "1.22", "r5", "v1.2"}
	installed := module.Pool{Versions: module.ListOf(versions)}
	for _, dep := range []string{"samtools", "samtools/1", "samtools/1.22", "samtools min=1.23", "samtools max=1.22", "samtools/r5", "samtools min=r1", "samtools/v1"} {
		want, err := module.ParseDep(dep)
		if err != nil {
			t.Fatal(err)
		}
		a, foundA, errA := module.Complete(want, "", installed)
		b, foundB, errB := module.Complete(want, "", Pool("samtools", slices.Clone(versions)))
		if errA != nil || errB != nil || foundA != foundB || a.Name != b.Name {
			t.Errorf("%s: installed %q %v %v, conda %q %v %v", dep, a.Name, foundA, errA, b.Name, foundB, errB)
		}
	}
}
